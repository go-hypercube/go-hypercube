package web

import (
	"fmt"
	"io/fs"
	"net/http"
	"time"

	"github.com/go-hypercube/go-hypercube/appkey"
	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
	"github.com/go-hypercube/go-hypercube/session"
	jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"
)

// Options controls HTTP serving, browser sessions, templates, and error rendering.
// Start from DefaultOptions when supplying a complete configuration with WithOptions.
// The server validates options during preparation, before accepting requests.
type Options struct {
	// LocaleResolver optionally selects a language before routing. Empty, invalid,
	// or unsupported results fall through to Accept-Language and the default.
	LocaleResolver                                                             func(*http.Request) string
	Address                                                                    string
	ReadHeaderTimeout, ReadTimeout, WriteTimeout, IdleTimeout, ShutdownTimeout time.Duration
	MaxBodyBytes                                                               int64
	SessionCookie                                                              string
	// Sessions overrides the application session provider for browser routes.
	Sessions *session.Provider
	CSRFKey  []byte
	// CSRFKeys supplies immutable purpose keys for graceful rotation.
	CSRFKeys    appkey.Set
	Development bool
	Templates   fs.FS
	// JSONCodec handles JSON binding, response helpers, and framework errors.
	// It must be non-nil and safe for concurrent requests.
	JSONCodec jsoncodec.Codec
	// ErrorHandler replaces the default error renderer when non-nil. It must write
	// through the supplied Context; it is not called after a response has started.
	ErrorHandler func(*Context, error)
}

// Option changes server settings after defaults are selected.
// Options supplied to New are applied in order during preparation.
type Option func(*Options)

// DefaultOptions returns the default address, body limit, timeouts, and session
// settings. Browser routes also require a 32-byte CSRF key; no key is generated.
func DefaultOptions() Options {
	return Options{
		Address: ":8080", ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second,
		IdleTimeout: 60 * time.Second, ShutdownTimeout: 30 * time.Second, MaxBodyBytes: 1 << 20,
		SessionCookie: "hypercube_session",
		JSONCodec:     jsoncodec.Stdlib{},
	}
}

// WithOptions replaces all settings, including defaults.
// Start with DefaultOptions to retain defaults for fields you do not customize.
func WithOptions(o Options) Option { return func(dst *Options) { *dst = o } }

// WithJSONCodec selects the codec for this server's JSON requests and responses.
// A nil codec is rejected during preparation. The codec must be concurrency safe.
func WithJSONCodec(codec jsoncodec.Codec) Option {
	return func(o *Options) { o.JSONCodec = codec }
}

// WithTemplates sets the filesystem whose .html files are parsed during preparation.
// View renders templates by their file names or names declared with define.
func WithTemplates(f fs.FS) Option { return func(o *Options) { o.Templates = f } }

// WithAddress sets the TCP listen address used by Run.
func WithAddress(addr string) Option { return func(o *Options) { o.Address = addr } }

// WithCSRFKey sets the raw 32-byte authentication key required for browser routes.
// The key is copied when the option is applied during preparation.
func WithCSRFKey(key []byte) Option {
	return func(o *Options) { o.CSRFKey = append([]byte(nil), key...); o.CSRFKeys = appkey.Set{} }
}

// WithDevelopment allows local HTTP requests by disabling Secure on session and
// CSRF cookies and enabling plaintext CSRF handling. Use it only for development.
func WithDevelopment(enabled bool) Option { return func(o *Options) { o.Development = enabled } }

// validate checks required limits and timeouts, plus CSRF and cookie settings
// when at least one browser route is registered.
func (o Options) validate(browser bool) error {
	if reflectutil.IsNil(o.JSONCodec) {
		return fmt.Errorf("JSON codec is required")
	}
	if o.Address == "" || o.MaxBodyBytes <= 0 {
		return fmt.Errorf("HTTP address and positive body limit are required")
	}
	for _, d := range []time.Duration{o.ReadHeaderTimeout, o.ReadTimeout, o.WriteTimeout, o.IdleTimeout, o.ShutdownTimeout} {
		if d <= 0 {
			return fmt.Errorf("HTTP and session timeouts must be positive")
		}
	}
	if browser {
		if len(o.CSRFKey) != 32 {
			return fmt.Errorf("browser routes require a 32-byte CSRFKey through Options or WithCSRFKey")
		}
		if err := (&http.Cookie{Name: o.SessionCookie, Value: "token"}).Valid(); err != nil {
			return fmt.Errorf("session cookie: %w", err)
		}
	}
	return nil
}

// WithSessionProvider selects browser session storage independently of authentication.
func WithSessionProvider(p *session.Provider) Option { return func(o *Options) { o.Sessions = p } }
