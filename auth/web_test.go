package auth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/config"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/session"
	"github.com/go-hypercube/go-hypercube/web"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	memoryqueue "github.com/go-hypercube/hypercube-queue-memory"
)

func authSite(t *testing.T, f *fixture, configure func(*Options)) (*httptest.Server, *http.Client, *app.App) {
	t.Helper()
	f.clock.micros.Store(time.Now().UTC().UnixMicro())
	cfg, e := config.NewEnvConfigFromString("")
	must(t, e)
	application, e := app.New(&app.Options{Translator: f.s.options.Translator, Config: cfg, Database: f.db, DatabaseDialect: database.SQLite, Cache: memorycache.New(), Queue: memoryqueue.New(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	must(t, e)
	o := f.s.options
	o.Store = f.store
	o.UI = true
	if configure != nil {
		configure(&o)
	}
	p, e := New(o)
	must(t, e)
	must(t, application.UsePlugin(p))
	site := web.New(application, web.WithCSRFKey([]byte(strings.Repeat("c", 32))), web.WithDevelopment(true))
	site.Web(func(r *web.Router) {
		r.Get("/verified", func(c *web.Context) error { return c.Text(200, "verified") }).Middleware(RequireAuth(SessionGuard), RequireVerified(Email))
	})
	site.API("/test", func(r *web.Router) {
		r.Get("/session-data", func(c *web.Context) error {
			data, err := c.Session()
			if err != nil {
				return err
			}
			if value := c.Query("value"); value != "" {
				data.Put("value", value)
			}
			value, _ := data.Get("value")
			return c.JSON(200, map[string]string{"value": value})
		}).Middleware(RequireAuth(BearerGuard))
	})
	handler, e := site.Handler(context.Background())
	must(t, e)
	server := httptest.NewTLSServer(handler)
	jar, e := cookiejar.New(nil)
	must(t, e)
	client := server.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	t.Cleanup(func() {
		server.Close()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		must(t, application.Shutdown(ctx))
	})
	return server, client, application
}

// TestPluginCoreServices verifies auth inherits typed dependencies and preserves session overrides.
func TestPluginCoreServices(t *testing.T) {
	for _, test := range []struct {
		// name identifies the session selection policy under test.
		name string
		// override selects an explicit auth session provider.
		override bool
	}{
		{name: "application defaults"},
		{name: "session override", override: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, nil)
			var expected *session.Provider
			_, _, application := authSite(t, f, func(o *Options) {
				translator, err := i18n.New(i18n.Options{})
				must(t, err)
				o.Translator = translator
				o.Sessions = nil
				if test.override {
					cfg, err := config.NewEnvConfigFromString("")
					must(t, err)
					expected, err = session.FromConfig(cfg, memorycache.New())
					must(t, err)
					o.Sessions = expected
				}
			})
			if !test.override {
				expected = application.Sessions()
			}
			service := app.Resolve[*Service](application)
			if service.options.Sessions != expected {
				t.Fatal("auth did not retain the selected session provider")
			}
			if service.options.Translator != application.Translator() {
				t.Fatal("auth did not inherit the application translator")
			}
		})
	}
}

func httpJSON(t *testing.T, client *http.Client, method, address string, data any, token string) (int, []byte, *http.Response) {
	t.Helper()
	var body io.Reader
	if data != nil {
		b, e := json.Marshal(data)
		must(t, e)
		body = bytes.NewReader(b)
	}
	req, e := http.NewRequest(method, address, body)
	must(t, e)
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	response, e := client.Do(req)
	must(t, e)
	defer func() { _ = response.Body.Close() }()
	b, e := io.ReadAll(response.Body)
	must(t, e)
	return response.StatusCode, b, response
}

func TestAPIRegistrationGuardsAndLogout(t *testing.T) {
	f := newFixture(t, nil)
	server, client, application := authSite(t, f, nil)
	code, b, _ := httpJSON(t, client, "POST", server.URL+"/api/auth/register", map[string]any{"kind": "email", "value": "api@example.com"}, "")
	if code != 200 {
		t.Fatalf("register %d %s", code, b)
	}
	var pending Result
	must(t, json.Unmarshal(b, &pending))
	message := f.message(t)
	code, b, _ = httpJSON(t, client, "POST", server.URL+"/api/auth/register/complete", map[string]any{"challenge": pending.Challenge, "code": message.Code, "password": testPassword}, "")
	if code != 200 {
		t.Fatalf("complete %d %s", code, b)
	}
	var login Result
	must(t, json.Unmarshal(b, &login))
	code, b, _ = httpJSON(t, client, "GET", server.URL+"/api/auth/me", nil, login.Tokens.AccessToken)
	if code != 200 {
		t.Fatalf("me %d %s", code, b)
	}
	code, _, _ = httpJSON(t, client, "GET", server.URL+"/api/auth/me", nil, "")
	if code != 401 {
		t.Fatalf("unauthenticated=%d", code)
	}
	code, _, _ = httpJSON(t, client, "GET", server.URL+"/verified", nil, login.Tokens.AccessToken)
	if code != 303 {
		t.Fatal("browser accepted bearer token")
	}
	code, b, _ = httpJSON(t, client, "POST", server.URL+"/api/auth/logout", map[string]any{}, login.Tokens.AccessToken)
	if code != 200 {
		t.Fatalf("logout %d %s", code, b)
	}
	code, _, _ = httpJSON(t, client, "GET", server.URL+"/api/auth/me", nil, login.Tokens.AccessToken)
	if code != 401 {
		t.Fatal("revoked token accepted")
	}
	directory := app.Resolve[UserDirectory](application)
	user, e := directory.User(f.ctx, login.Principal.UserID)
	must(t, e)
	if user.ID == "" {
		t.Fatal("dependent plugin cannot resolve users")
	}
}

func htmlField(t *testing.T, b []byte, name string) string {
	t.Helper()
	match := regexp.MustCompile("name=\"" + regexp.QuoteMeta(name) + "\" value=\"([^\"]+)\"").FindSubmatch(b)
	if len(match) != 2 {
		t.Fatalf("field %s absent: %s", name, b)
	}
	return html.UnescapeString(string(match[1]))
}

func postForm(t *testing.T, client *http.Client, address string, values url.Values) (int, []byte, *http.Response) {
	t.Helper()
	req, e := http.NewRequest(http.MethodPost, address, strings.NewReader(values.Encode()))
	must(t, e)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", address)
	response, e := client.Do(req)
	must(t, e)
	defer func() { _ = response.Body.Close() }()
	b, e := io.ReadAll(response.Body)
	must(t, e)
	return response.StatusCode, b, response
}

func TestBrowserFormsCSRFRememberAndSessionRotation(t *testing.T) {
	f := newFixture(t, nil)
	server, client, _ := authSite(t, f, nil)
	f.register(t, "browser@example.com", BearerGuard)
	code, b, _ := httpJSON(t, client, "GET", server.URL+"/auth/login", nil, "")
	if code != 200 {
		t.Fatalf("login page %d %s", code, b)
	}
	csrf := htmlField(t, b, "_token")
	code, _, _ = postForm(t, client, server.URL+"/auth/login", url.Values{"kind": {"email"}, "value": {"browser@example.com"}, "password": {testPassword}})
	if code != 403 {
		t.Fatal("browser login accepted missing CSRF")
	}
	code, b, response := postForm(t, client, server.URL+"/auth/login", url.Values{"_token": {csrf}, "kind": {"email"}, "value": {"browser@example.com"}, "password": {testPassword}, "remember": {"true"}})
	if code != 303 {
		t.Fatalf("login %d %s", code, b)
	}
	var session *http.Cookie
	for _, cookie := range response.Cookies() {
		if cookie.Name == "hypercube_session" {
			session = cookie
		}
	}
	if session == nil || session.MaxAge < 29*24*3600 {
		t.Fatalf("remember cookie: %+v", session)
	}
	code, b, _ = httpJSON(t, client, "GET", server.URL+"/verified", nil, "")
	if code != 200 {
		t.Fatalf("browser access %d %s", code, b)
	}
	code, _, _ = httpJSON(t, client, "GET", server.URL+"/api/auth/me", nil, "")
	if code != 401 {
		t.Fatal("API accepted browser session")
	}
	code, b, _ = httpJSON(t, client, "GET", server.URL+"/auth/account", nil, "")
	if code != 200 {
		t.Fatalf("account %d %s", code, b)
	}
	csrf = htmlField(t, b, "_token")
	code, b, _ = postForm(t, client, server.URL+"/auth/logout", url.Values{"_token": {csrf}})
	if code != 200 {
		t.Fatalf("logout %d %s", code, b)
	}
	// Reintroducing the old cookie cannot restore the SQL grant.
	req, e := http.NewRequest(http.MethodGet, server.URL+"/verified", nil)
	must(t, e)
	req.AddCookie(session)
	rawClient := *server.Client()
	rawClient.Jar = nil
	raw := &rawClient
	raw.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, e := raw.Do(req)
	must(t, e)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatal("stale session restored access")
	}
}

// oauthNavigationURL checks the document handoff that ends the form submission
// before a Refresh navigation leaves the application's form-action policy.
func oauthNavigationURL(t *testing.T, b []byte, response *http.Response) string {
	t.Helper()
	if response.StatusCode != http.StatusOK || response.Header.Get("Location") != "" {
		t.Fatalf("expected an OAuth handoff document, got %d %s", response.StatusCode, b)
	}
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/html") {
		t.Fatal("OAuth handoff must render an HTML document")
	}
	if !strings.Contains(response.Header.Get("Content-Security-Policy"), "form-action 'self';") {
		t.Fatal("OAuth handoff weakened the form-action policy")
	}
	if response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("Referrer-Policy") != "same-origin" {
		t.Fatal("OAuth handoff must protect authorization parameters")
	}
	address, ok := strings.CutPrefix(response.Header.Get("Refresh"), "0;url=")
	if !ok || address == "" {
		t.Fatal("OAuth handoff is missing its automatic navigation")
	}
	link := regexp.MustCompile(`href="([^"]+)"`).FindSubmatch(b)
	if len(link) != 2 || html.UnescapeString(string(link[1])) != address {
		t.Fatal("OAuth handoff is missing a matching fallback link")
	}
	return address
}

// TestBrowserOAuthUsesDocumentNavigation covers sign-in and account linking with
// the built-in UI while retaining direct redirects for applications without it.
func TestBrowserOAuthUsesDocumentNavigation(t *testing.T) {
	for _, ui := range []bool{true, false} {
		name := "without_ui"
		if ui {
			name = "with_ui"
		}
		t.Run(name, func(t *testing.T) {
			provider := newProtocolServer(t)
			f := newFixture(t, func(o *Options) {
				o.BaseURL = "https://app.example"
				o.Providers["oidc"] = provider.provider()
			})
			server, client, _ := authSite(t, f, func(o *Options) { o.UI = ui })
			f.register(t, "oauth@example.com", SessionGuard)
			_, b, _ := httpJSON(t, client, http.MethodGet, server.URL+"/auth/csrf", nil, "")
			var payload map[string]string
			must(t, json.Unmarshal(b, &payload))
			code, b, _ := postForm(t, client, server.URL+"/auth/login", url.Values{"_token": {payload["csrf_token"]}, "kind": {"email"}, "value": {"oauth@example.com"}, "password": {testPassword}})
			if ui && code != http.StatusSeeOther || !ui && code != http.StatusOK {
				t.Fatalf("login %d %s", code, b)
			}
			for _, action := range []struct{ page, path string }{
				{"/auth/login", "/auth/oauth/oidc"},
				{"/auth/account", "/auth/oauth/oidc/link"},
			} {
				t.Run(action.path, func(t *testing.T) {
					_, b, _ := httpJSON(t, client, http.MethodGet, server.URL+"/auth/csrf", nil, "")
					must(t, json.Unmarshal(b, &payload))
					csrf := payload["csrf_token"]
					if ui {
						code, page, response := httpJSON(t, client, http.MethodGet, server.URL+action.page, nil, "")
						if code != http.StatusOK || !strings.Contains(string(page), `action="`+action.path+`"`) || !strings.Contains(response.Header.Get("Content-Security-Policy"), "form-action 'self';") {
							t.Fatalf("missing protected provider form: %d %s", code, page)
						}
						if response.Header.Get("Referrer-Policy") != "same-origin" {
							t.Fatal("browser forms need a non-opaque same-origin Origin for CSRF")
						}
						csrf = htmlField(t, page, "_token")
					}
					code, _, _ := postForm(t, client, server.URL+action.path, nil)
					if code != http.StatusForbidden {
						t.Fatalf("OAuth start accepted missing CSRF: %d", code)
					}
					code, b, response := postForm(t, client, server.URL+action.path, url.Values{"_token": {csrf}})
					address := response.Header.Get("Location")
					if ui {
						address = oauthNavigationURL(t, b, response)
					} else if code != http.StatusSeeOther || response.Header.Get("Refresh") != "" {
						t.Fatalf("expected a direct redirect without UI: %d %s", code, b)
					}
					authorize, e := url.Parse(address)
					must(t, e)
					q := authorize.Query()
					if authorize.Scheme+"://"+authorize.Host != provider.server.URL || authorize.Path != "/authorize" || q.Get("state") == "" || q.Get("nonce") == "" || q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
						t.Fatalf("incorrect authorization navigation: %s", address)
					}
					if strings.HasSuffix(action.path, "/link") && q.Get("prompt") != "login" {
						t.Fatal("account linking must request fresh authentication")
					}
				})
			}
		})
	}
}

func TestAppleStyleCrossSitePOSTResumesOnlyBoundBrowser(t *testing.T) {
	provider := newProtocolServer(t)
	f := newFixture(t, func(o *Options) { o.BaseURL = "https://app.example"; o.Providers["apple"] = provider.provider() })
	server, client, _ := authSite(t, f, nil)
	_, b, _ := httpJSON(t, client, "GET", server.URL+"/auth/login", nil, "")
	csrf := htmlField(t, b, "_token")
	_, b, response := postForm(t, client, server.URL+"/auth/oauth/apple", url.Values{"_token": {csrf}})
	authorize, e := url.Parse(oauthNavigationURL(t, b, response))
	must(t, e)
	q := authorize.Query()
	providerCode := provider.code(t, "web-client", "apple-user", q.Get("nonce"), q.Get("code_challenge"))
	outsiderClient := *server.Client()
	outsiderClient.Jar = nil
	outsider := &outsiderClient
	outsider.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	code, b, response := postForm(t, outsider, server.URL+"/api/auth/callbacks/apple", url.Values{"state": {q.Get("state")}, "code": {providerCode}})
	if code != 303 {
		t.Fatalf("callback %d %s", code, b)
	}
	completion := server.URL + response.Header.Get("Location")
	code, _, _ = httpJSON(t, outsider, "GET", completion, nil, "")
	if code == 303 {
		t.Fatal("unbound browser authenticated")
	}
	code, b, _ = httpJSON(t, client, "GET", completion, nil, "")
	if code != 303 {
		t.Fatalf("bound completion %d %s", code, b)
	}
	code, b, _ = httpJSON(t, client, "GET", server.URL+"/auth/me", nil, "")
	if code != 200 {
		t.Fatalf("user %d %s", code, b)
	}
}

type dependentPlugin struct{ resolved bool }

func (*dependentPlugin) Name() string    { return "profile-test" }
func (*dependentPlugin) Version() string { return "v0.1.0" }
func (*dependentPlugin) Dependencies() []plugin.DependencyDesc {
	return []plugin.DependencyDesc{{ID: "auth", Version: "v0.1.0"}}
}

func (p *dependentPlugin) Register(_ context.Context, a *plugin.App) (*plugin.Registration, error) {
	_, p.resolved = plugin.TryResolve[UserDirectory](*a)
	return &plugin.Registration{}, nil
}
func (*dependentPlugin) Boot(context.Context, *plugin.App) error { return nil }

func TestDefaultPluginMigrationsAndDependencies(t *testing.T) {
	f := newFixture(t, nil)
	db, e := sql.Open("sqlite3", filepath.Join(t.TempDir(), "plugin.db")+"?_foreign_keys=on")
	must(t, e)
	t.Cleanup(func() { _ = db.Close() })
	cfg, e := config.NewEnvConfigFromString("")
	must(t, e)
	application, e := app.New(&app.Options{Translator: f.s.options.Translator, Config: cfg, Database: db, DatabaseDialect: database.SQLite, Cache: memorycache.New(), Queue: memoryqueue.New(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	must(t, e)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		must(t, application.Shutdown(ctx))
	})
	authentication, e := New(f.s.options)
	must(t, e)
	dependent := &dependentPlugin{}
	must(t, application.UsePlugin(dependent, authentication))
	must(t, application.Setup(t.Context()))
	if !dependent.resolved {
		t.Fatal("dependent plugin could not resolve user directory")
	}
	must(t, application.MigrateAllUp(t.Context()))
	must(t, application.MigrateAllUp(t.Context()))
	must(t, application.Boot(t.Context()))
	service := app.Resolve[*Service](application)
	token, e := service.BeginRegistration(t.Context(), Email, "plugin@example.com", "ip")
	must(t, e)
	message := f.message(t)
	result, e := service.CompleteRegistration(t.Context(), token, message.Code, testPassword, LoginOptions{Guard: BearerGuard})
	must(t, e)
	if result.Principal == nil || result.Tokens == nil {
		t.Fatal("plugin did not provide a working default store")
	}
}

func TestCustomBrowserScreensCanBootstrapCSRF(t *testing.T) {
	f := newFixture(t, nil)
	server, client, _ := authSite(t, f, func(o *Options) { o.UI = false })
	f.register(t, "custom@example.com", SessionGuard)
	status, b, _ := httpJSON(t, client, http.MethodGet, server.URL+"/auth/csrf", nil, "")
	if status != 200 {
		t.Fatalf("CSRF bootstrap %d %s", status, b)
	}
	var payload map[string]string
	must(t, json.Unmarshal(b, &payload))
	status, b, _ = postForm(t, client, server.URL+"/auth/login", url.Values{"_token": {payload["csrf_token"]}, "kind": {"email"}, "value": {"custom@example.com"}, "password": {testPassword}})
	if status != 200 {
		t.Fatalf("headless browser login %d %s", status, b)
	}
	status, b, _ = httpJSON(t, client, http.MethodGet, server.URL+"/auth/me", nil, "")
	if status != 200 {
		t.Fatalf("authenticated browser %d %s", status, b)
	}
}
