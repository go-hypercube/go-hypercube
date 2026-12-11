package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/i18n"
	jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/language"
)

// localizedRequest sends a request without an HTTP client rewriting its language or redirects.
func localizedRequest(h http.Handler, method, target, body, locale string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Header.Set("Accept-Language", locale)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestFrameworkLocalization catches language resolution occurring too late for fallback errors.
func TestFrameworkLocalization(t *testing.T) {
	translator, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{"custom.ar.json": {Data: []byte(`{"web.not_found":"صفحة التطبيق مفقودة","validation.required":"أدخل {{.Field}}"}`)}}})
	require.NoError(t, err)
	s := testSite(t, func(o *app.Options) { o.Translator = translator })
	s.API("/api", func(r *Router) {
		r.Post("/validate", func(c *Context) error {
			var value struct {
				Email string `json:"email" validate:"required"`
			}
			return c.BindAndValidate(&value)
		})
		r.Get("/literal", func(*Context) error { return Abort(400, "literal text") })
	})
	h := prepare(t, s)
	w := localizedRequest(h, "GET", "/api/missing", "", "ar-SY, en;q=0.5")
	require.Equal(t, 404, w.Code)
	require.JSONEq(t, `{"message":"صفحة التطبيق مفقودة"}`, w.Body.String())
	require.Equal(t, "ar", w.Header().Get("Content-Language"))
	require.Contains(t, w.Header().Values("Vary"), "Accept-Language")
	w = localizedRequest(h, "POST", "/api/validate", `{}`, "ar")
	require.Equal(t, 422, w.Code)
	require.JSONEq(t, `{"message":"فشل التحقق من البيانات","errors":{"email":[{"code":"required","message":"أدخل email"}]}}`, w.Body.String())
	w = localizedRequest(h, "GET", "/api/literal", "", "ar")
	require.JSONEq(t, `{"message":"literal text"}`, w.Body.String())
}

// TestBrokenTranslationUsesIndependentErrorFallback catches overrides breaking error rendering.
func TestBrokenTranslationUsesIndependentErrorFallback(t *testing.T) {
	translator, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{"broken.en.json": {Data: []byte(`{"web.not_found":"prefix {{.Missing}}","web.internal_server_error":"{{.AlsoMissing}}"}`)}}})
	require.NoError(t, err)
	s := testSite(t, func(o *app.Options) { o.Translator = translator })
	s.API("/api", func(*Router) {})
	w := localizedRequest(prepare(t, s), "GET", "/api/missing", "", "en")
	require.Equal(t, 500, w.Code)
	require.Contains(t, w.Body.String(), "Internal Server Error")
	require.NotContains(t, w.Body.String(), "prefix")
	require.NotContains(t, w.Body.String(), "Missing")
}

// TestRequestLocaleIsolation catches cross-request state leakage and unescaped template output.
func TestRequestLocaleIsolation(t *testing.T) {
	s := testSite(t)
	s.options = append(s.options, WithTemplates(fstest.MapFS{"page.html": {Data: []byte(`<html lang="{{locale}}" dir="{{dir}}">{{t .}}</html>`)}}))
	s.API("/api", func(r *Router) {
		r.Get("/page", func(c *Context) error { return c.View("page.html", i18n.Message{ID: "web.not_found"}) })
	})
	h := prepare(t, s)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		for _, locale := range []string{"en", "ar"} {
			wg.Go(func() {
				w := localizedRequest(h, "GET", "/api/page", "", locale)
				if w.Code != 200 || !strings.Contains(w.Body.String(), `lang="`+locale+`"`) {
					t.Errorf("locale %s: %d %s", locale, w.Code, w.Body.String())
				}
			})
		}
	}
	wg.Wait()
}

// TestLocaleResolverAndExplicitContext catches incorrectly applying the header before an override.
func TestLocaleResolverAndExplicitContext(t *testing.T) {
	s := testSite(t)
	s.options = append(s.options, func(o *Options) { o.LocaleResolver = func(*http.Request) string { return "ar-SY" } })
	s.API("/api", func(*Router) {})
	h := prepare(t, s)
	w := localizedRequest(h, "GET", "/api/missing", "", "en")
	require.Equal(t, "ar", w.Header().Get("Content-Language"))
	r := httptest.NewRequest(http.MethodGet, "/api/missing", nil)
	r = r.WithContext(i18n.WithLocale(r.Context(), language.English))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	require.Equal(t, "en", w.Header().Get("Content-Language"))
}

// TestBrowserValidationUsesDestinationLocale catches rendering violations before redirecting.
func TestBrowserValidationUsesDestinationLocale(t *testing.T) {
	s := testSite(t)
	s.options = append(s.options, WithTemplates(fstest.MapFS{"form.html": {Data: []byte(`{{range fieldErrors "name"}}<p>{{.}}</p>{{end}}`)}}))
	s.Web(func(r *Router) {
		r.Get("/token", func(c *Context) error { return c.Text(200, c.CSRFToken()) })
		r.Get("/form", func(c *Context) error { return c.View("form.html", nil) })
		r.Post("/form", func(c *Context) error {
			var input struct {
				Name string `schema:"name" validate:"required"`
			}
			return c.BindAndValidate(&input)
		})
	})
	h := prepare(t, s)
	token := request(h, "GET", "/token", "", "", nil)
	cookies := token.Result().Cookies()
	form := url.Values{"_token": {token.Body.String()}}
	w := request(h, "POST", "/form", form.Encode(), "application/x-www-form-urlencoded", cookies)
	require.Equal(t, 303, w.Code, w.Body.String())
	cookies = mergeCookies(cookies, w.Result().Cookies())
	r := httptest.NewRequest(http.MethodGet, "/form", nil)
	r.Header.Set("Accept-Language", "ar")
	for _, cookie := range cookies {
		r.AddCookie(cookie)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "name مطلوب.")
	require.NotContains(t, w.Body.String(), "required")
}

// TestCSRFAndShutdownMessagesAreLocalized covers errors outside endpoint execution.
func TestCSRFAndShutdownMessagesAreLocalized(t *testing.T) {
	translator, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{"app.ar.json": {Data: []byte(`{"web.shutting_down":"الخدمة مغلقة"}`)}}})
	require.NoError(t, err)
	s := testSite(t, func(o *app.Options) { o.Translator = translator })
	s.Web(func(r *Router) { r.Post("/form", ok) })
	w := localizedRequest(prepare(t, s), "POST", "/form", "{}", "ar")
	require.Equal(t, 403, w.Code)
	require.Contains(t, w.Body.String(), "رمز حماية الطلب غير صالح")
	s.config.LocaleResolver = func(*http.Request) string { t.Error("resolver called during shutdown"); return "en" }
	tracker := &requestTracker{done: make(chan struct{}), reject: s.shutdownRejector()}
	tracker.stop()
	h := tracker.wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("request admitted during shutdown") }))
	w = localizedRequest(h, "GET", "/form", "", "ar-SY")
	require.Equal(t, 503, w.Code)
	require.Equal(t, "الخدمة مغلقة\n", w.Body.String())
}

// TestCodecFallbackCanBeOverridden catches a hardcoded fallback bypassing valid application catalogs.
func TestCodecFallbackCanBeOverridden(t *testing.T) {
	translator, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{"app.ar.json": {Data: []byte(`{"web.internal_server_error":"عطل في التطبيق"}`)}}})
	require.NoError(t, err)
	s := testSite(t, func(o *app.Options) { o.Translator = translator })
	s.options = append(s.options, WithJSONCodec(failedJSONCodec{jsoncodec.Stdlib{}}))
	s.API("/api", func(*Router) {})
	w := localizedRequest(prepare(t, s), "GET", "/api/missing", "", "ar")
	require.Equal(t, 500, w.Code)
	require.Equal(t, "عطل في التطبيق", w.Body.String())
	require.Equal(t, "ar", w.Header().Get("Content-Language"))
}

// TestRepeatedLanguageFieldsAndEmergencyMetadata catches first-header-only negotiation and stale fallback headers.
func TestRepeatedLanguageFieldsAndEmergencyMetadata(t *testing.T) {
	s := testSite(t)
	s.API("/api", func(*Router) {})
	h := prepare(t, s)
	r := httptest.NewRequest(http.MethodGet, "/api/missing", nil)
	r.Header.Add("Accept-Language", "en;q=0.1")
	r.Header.Add("Accept-Language", "ar;q=1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	require.Equal(t, "ar", w.Header().Get("Content-Language"))
	w = httptest.NewRecorder()
	s.shutdownRejector().ServeHTTP(w, r)
	require.Equal(t, "ar", w.Header().Get("Content-Language"))
	translator, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{"ar.json": {Data: []byte(`{"web.not_found":"{{.Missing}}","web.internal_server_error":"خطأ التطبيق"}`)}}})
	require.NoError(t, err)
	s = testSite(t, func(o *app.Options) { o.Translator = translator })
	s.options = append(s.options, WithJSONCodec(failedJSONCodec{jsoncodec.Stdlib{}}))
	s.API("/api", func(*Router) {})
	w = localizedRequest(prepare(t, s), "GET", "/api/missing", "", "ar")
	require.Equal(t, "خطأ التطبيق", w.Body.String())
	require.Equal(t, "ar", w.Header().Get("Content-Language"))
}

// TestValidationRedactsMapKeys catches request data being retained in response paths and session flashes.
func TestValidationRedactsMapKeys(t *testing.T) {
	type record struct {
		Contacts map[string]string `json:"contacts" validate:"dive,required"`
	}
	input := struct {
		Records []record `json:"records" validate:"dive"`
	}{Records: []record{{Contacts: map[string]string{"private@example.com": ""}}}}
	s := testSite(t)
	validate := func(c *Context) error { return c.Validate(input) }
	s.API("/api", func(r *Router) { r.Post("/map", validate) })
	s.Web(func(r *Router) {
		r.Get("/token", func(c *Context) error { return c.Text(200, c.CSRFToken()) })
		r.Post("/map", validate)
		r.Get("/flash", func(c *Context) error {
			session, err := c.Session()
			if err != nil {
				return err
			}
			return c.Text(200, session.Flashed("errors"))
		})
	})
	h := prepare(t, s)
	w := localizedRequest(h, "POST", "/api/map", "{}", "en")
	require.Equal(t, 422, w.Code)
	require.NotContains(t, w.Body.String(), "private@example.com")
	require.Contains(t, w.Body.String(), "records[0].contacts[*]")
	token := request(h, "GET", "/token", "", "", nil)
	cookies := token.Result().Cookies()
	w = request(h, "POST", "/map", url.Values{"_token": {token.Body.String()}}.Encode(), "application/x-www-form-urlencoded", cookies)
	require.Equal(t, 303, w.Code)
	cookies = mergeCookies(cookies, w.Result().Cookies())
	w = request(h, "GET", "/flash", "", "", cookies)
	require.NotContains(t, w.Body.String(), "private@example.com")
	require.Contains(t, w.Body.String(), "records[0].contacts[*]")
}
