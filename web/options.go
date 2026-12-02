package web

import (
	"encoding/base64"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"time"

	"github.com/go-hypercube/go-hypercube/config"
	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
	jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"
)

// Options controls HTTP serving, browser sessions, templates, and error rendering.
// Start from DefaultOptions when supplying a complete configuration with WithOptions.
// The server validates options during preparation, before accepting requests.
type Options struct {
	Address                                                                    string
	ReadHeaderTimeout, ReadTimeout, WriteTimeout, IdleTimeout, ShutdownTimeout time.Duration
	MaxBodyBytes                                                               int64
	SessionLifetime, StoreTimeout                                              time.Duration
	SessionPrefix, SessionCookie                                               string
	CSRFKey                                                                    []byte
	Development                                                                bool
	Templates                                                                  fs.FS
	// JSONCodec handles JSON binding, response helpers, and framework errors.
	// It must be non-nil and safe for concurrent requests.
	JSONCodec jsoncodec.Codec
	// ErrorHandler replaces the default error renderer when non-nil. It must write
	// through the supplied Context; it is not called after a response has started.
	ErrorHandler func(*Context, error)
}

// Option changes server settings after application configuration is read.
// Options supplied to New are applied in order during preparation.
type Option func(*Options)

// DefaultOptions returns the default address, body limit, timeouts, and session
// settings. Browser routes also require a 32-byte CSRF key; no key is generated.
func DefaultOptions() Options {
	return Options{
		Address: ":8080", ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second,
		IdleTimeout: 60 * time.Second, ShutdownTimeout: 30 * time.Second, MaxBodyBytes: 1 << 20,
		SessionLifetime: 2 * time.Hour, StoreTimeout: 5 * time.Second, SessionPrefix: "hypercube:web:session:", SessionCookie: "hypercube_session",
		JSONCodec: jsoncodec.Stdlib{},
	}
}

// WithOptions replaces all settings, including application configuration values.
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
	return func(o *Options) { o.CSRFKey = append([]byte(nil), key...) }
}

// WithDevelopment allows local HTTP requests by disabling Secure on session and
// CSRF cookies and enabling plaintext CSRF handling. Use it only for development.
func WithDevelopment(enabled bool) Option { return func(o *Options) { o.Development = enabled } }

// OptionsFromConfig overlays HTTP_* and SESSION_* settings and APP_KEY onto
// DefaultOptions. Durations use time.ParseDuration syntax; APP_KEY is base64 encoded.
// Malformed values return an error naming the setting. Missing settings keep their
// defaults. Preparation validates positive limits, timeouts, and browser-only
// requirements, including a decoded 32-byte APP_KEY.
func OptionsFromConfig(c config.Config) (Options, error) {
	o := DefaultOptions()
	strings := map[string]*string{"HTTP_ADDR": &o.Address, "SESSION_PREFIX": &o.SessionPrefix, "SESSION_COOKIE": &o.SessionCookie}
	for key, dst := range strings {
		if v, ok := c.Lookup(key); ok {
			*dst = v
		}
	}
	durations := map[string]*time.Duration{"HTTP_READ_HEADER_TIMEOUT": &o.ReadHeaderTimeout, "HTTP_READ_TIMEOUT": &o.ReadTimeout, "HTTP_WRITE_TIMEOUT": &o.WriteTimeout, "HTTP_IDLE_TIMEOUT": &o.IdleTimeout, "HTTP_SHUTDOWN_TIMEOUT": &o.ShutdownTimeout, "SESSION_LIFETIME": &o.SessionLifetime, "SESSION_STORE_TIMEOUT": &o.StoreTimeout}
	for key, dst := range durations {
		if v, ok := c.Lookup(key); ok {
			d, err := time.ParseDuration(v)
			if err != nil {
				return o, fmt.Errorf("%s: %w", key, err)
			}
			*dst = d
		}
	}
	if v, ok := c.Lookup("HTTP_MAX_BODY_BYTES"); ok {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return o, fmt.Errorf("HTTP_MAX_BODY_BYTES: %w", err)
		}
		o.MaxBodyBytes = n
	}
	if v, ok := c.Lookup("HTTP_DEVELOPMENT"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return o, fmt.Errorf("HTTP_DEVELOPMENT: %w", err)
		}
		o.Development = b
	}
	if v, ok := c.Lookup("APP_KEY"); ok {
		key, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return o, fmt.Errorf("APP_KEY: %w", err)
		}
		o.CSRFKey = key
	}
	return o, nil
}

// validate checks required limits and timeouts, plus CSRF and cookie settings
// when at least one browser route is registered.
func (o Options) validate(browser bool) error {
	if reflectutil.IsNil(o.JSONCodec) {
		return fmt.Errorf("JSON codec is required")
	}
	if o.Address == "" || o.MaxBodyBytes <= 0 {
		return fmt.Errorf("HTTP address and positive body limit are required")
	}
	for _, d := range []time.Duration{o.ReadHeaderTimeout, o.ReadTimeout, o.WriteTimeout, o.IdleTimeout, o.ShutdownTimeout, o.SessionLifetime, o.StoreTimeout} {
		if d <= 0 {
			return fmt.Errorf("HTTP and session timeouts must be positive")
		}
	}
	if browser {
		if len(o.CSRFKey) != 32 {
			return fmt.Errorf("browser routes require a base64-encoded 32-byte APP_KEY or WithCSRFKey")
		}
		if o.SessionPrefix == "" {
			return fmt.Errorf("session prefix is required")
		}
		if err := (&http.Cookie{Name: o.SessionCookie, Value: "token"}).Valid(); err != nil {
			return fmt.Errorf("session cookie: %w", err)
		}
	}
	return nil
}
