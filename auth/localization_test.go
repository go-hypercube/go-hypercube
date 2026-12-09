package auth

import (
	"context"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/language"
)

// TestAuthLocalizationOverrides catches untranslated built-in UI and auth error text.
func TestAuthLocalizationOverrides(t *testing.T) {
	translator, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{
		"app.ar.json": {Data: []byte(`{"auth.ui.sign_in":"دخول التطبيق","auth.error.unauthenticated":"يرجى دخول التطبيق"}`)},
		"app.en.json": {Data: []byte(`{"auth.ui.sign_in":"<strong>App login</strong>"}`)},
	}})
	require.NoError(t, err)
	f := newFixture(t, func(o *Options) { o.Translator = translator })
	server, client, _ := authSite(t, f, nil)
	for _, tc := range []struct {
		path, locale, want string
		status             int
	}{
		{"/auth/login", "ar", "دخول التطبيق", 200},
		{"/auth/login", "en", "&lt;strong&gt;App login&lt;/strong&gt;", 200},
		{"/api/auth/me", "ar", "يرجى دخول التطبيق", 401},
	} {
		req, err := http.NewRequest(http.MethodGet, server.URL+tc.path, nil)
		require.NoError(t, err)
		req.Header.Set("Accept-Language", tc.locale)
		response, err := client.Do(req)
		require.NoError(t, err)
		body, err := io.ReadAll(response.Body)
		require.NoError(t, response.Body.Close())
		require.NoError(t, err)
		require.Equal(t, tc.status, response.StatusCode, string(body))
		require.Contains(t, string(body), tc.want)
		if tc.path == "/auth/login" {
			require.Contains(t, string(body), `lang="`+tc.locale+`"`)
			if tc.locale == "ar" {
				require.Contains(t, string(body), `dir="rtl"`)
				require.Contains(t, string(body), `value="email"`)
			}
		} else {
			require.Contains(t, string(body), `"code":"unauthenticated"`)
		}
	}
}

// TestQueuedDeliveryPreservesLocale catches workers losing the originating request's language.
func TestQueuedDeliveryPreservesLocale(t *testing.T) {
	bounded, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	translator, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{"app.ar.json": {Data: []byte(`{"auth.delivery.sms.registration":"رمز التطبيق: {{.Code}}"}`)}}})
	require.NoError(t, err)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	type deliveryResult struct {
		message Message
		text    string
		err     error
	}
	result := make(chan deliveryResult, 1)
	f := newFixture(t, func(o *Options) {
		o.Translator = translator
		o.Sender = SenderFunc(func(ctx context.Context, m Message) error {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			text, err := i18n.Translate(ctx, i18n.Message{ID: "auth.delivery.sms.registration", Data: map[string]any{"Code": m.Code}})
			result <- deliveryResult{m, text, err}
			return err
		})
	})
	ctx, cancel := context.WithCancel(i18n.WithLocale(t.Context(), language.Arabic))
	t.Cleanup(cancel)
	_, err = f.s.BeginRegistration(ctx, Email, "locale@example.com", "192.0.2.1")
	require.NoError(t, err)
	select {
	case <-entered:
	case <-bounded.Done():
		t.Fatal("worker did not receive delivery")
	}
	cancel()
	unblock()
	select {
	case got := <-result:
		require.NoError(t, got.err)
		require.Equal(t, "ar", got.message.Locale)
		require.Equal(t, "رمز التطبيق: "+got.message.Code, got.text)
	case <-bounded.Done():
		t.Fatal("worker did not finish delivery")
	}
}

// TestLocalizedSMTPMessage catches invalid non-ASCII subjects and lost UTF-8 body text.
func TestLocalizedSMTPMessage(t *testing.T) {
	sender := &SMTP{From: "sender@example.com"}
	ctx := i18n.WithLocale(t.Context(), language.Arabic)
	message, err := sender.message(ctx, Message{Kind: Email, To: "recipient@example.com", Purpose: "registration", Code: "123456", Locale: "ar"})
	require.NoError(t, err)
	parsed, err := mail.ReadMessage(strings.NewReader(message))
	require.NoError(t, err)
	subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	require.NoError(t, err)
	require.Equal(t, "رمز المصادقة الخاص بك", subject)
	require.Equal(t, "quoted-printable", parsed.Header.Get("Content-Transfer-Encoding"))
	body, err := io.ReadAll(quotedprintable.NewReader(parsed.Body))
	require.NoError(t, err)
	require.Contains(t, string(body), "رمز التسجيل الخاص بك: 123456")
	require.NotContains(t, parsed.Header.Get("Subject"), "رمز")
	for _, octet := range []byte(message) {
		require.Less(t, octet, byte(128), "SMTP wire must be seven-bit safe")
	}
	sender.Template = func(Message) (string, string) { return "unsafe\r\nBcc: attacker@example.com", "body" }
	_, err = sender.message(ctx, Message{To: "recipient@example.com"})
	require.ErrorIs(t, err, ErrInvalidInput)
}
