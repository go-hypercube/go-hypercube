package auth

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/go-hypercube/go-hypercube/i18n"

	"github.com/go-hypercube/go-hypercube/config"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/ratelimiter"
	"github.com/go-hypercube/go-hypercube/session"
)

// Options configures first-party authentication; start with DefaultOptions.
type Options struct {
	// Translator configures standalone services; plugin services inherit the application translator.
	Translator *i18n.Translator
	// Sessions stores API data under authenticated grant IDs; the plugin defaults to app.Sessions().
	Sessions *session.Provider
	// AccessTokens optionally issues JWT or custom access credentials. Refresh tokens remain opaque.
	AccessTokens session.TokenStrategy
	// Email and Phone enable identifiers; Registration permits signup; Web and API mount routes; UI enables built-in screens.
	Email, Phone, Registration, Web, API, UI bool
	// MFA selects the default second-factor policy.
	MFA MFAMode
	// Issuer labels TOTP accounts; BaseURL identifies the public origin; WebPrefix and APIPrefix mount routes; LoginRedirect follows browser login.
	Issuer, BaseURL, WebPrefix, APIPrefix, LoginRedirect string
	// SessionLifetime and RememberLifetime bound browser grants; AccessLifetime and RefreshLifetime bound API credentials.
	SessionLifetime, RememberLifetime, AccessLifetime, RefreshLifetime time.Duration
	// ChallengeLifetime bounds challenges; RecentLifetime bounds reauthentication; ResendCooldown throttles delivery; DeliveryTimeout bounds sender calls.
	ChallengeLifetime, RecentLifetime, ResendCooldown, DeliveryTimeout time.Duration
	// ChallengeAttempts and IdentifierAttempts bound proof attempts; IPAttempts bounds source requests; HashConcurrency limits expensive hashes.
	ChallengeAttempts, IdentifierAttempts, IPAttempts, HashConcurrency int
	// Keys contains base64-decoded, random 32-byte keys. Keep old keys while their
	// encrypted records remain live. ActiveKey selects the key used for new data.
	Keys map[string][]byte
	// ActiveKey selects the key used for new encrypted state and proofs.
	ActiveKey string
	// Store overrides the plugin's default SQL authentication store.
	Store Store
	// NewRateLimiter is required and constructs each namespaced rule once per service.
	// It must preserve policy and support concurrent construction when shared by services.
	// The caller owns driver migrations, cleanup, clients, and database pools.
	NewRateLimiter func(namespace string, policy ratelimiter.Policy) (ratelimiter.Limiter, error)
	// Hasher overrides the default Argon2id password hasher.
	Hasher PasswordHasher
	// Sender delivers verification and recovery messages.
	Sender Sender
	// Providers maps route names to external identity adapters.
	Providers map[string]ExternalProvider
	// MobileRedirects lists exact allowed app callback URLs.
	MobileRedirects []string
	// Clock supplies the record and proof clock; defaults to time.Now. Rate drivers own their clocks.
	Clock func() time.Time
	// ClientIP extracts the source used for rate limits; configure trusted proxies explicitly.
	ClientIP func(*http.Request) string
	// RequireMFA can require a second factor for individual users.
	RequireMFA func(context.Context, User) bool
	// AllowLogin can reject login for application-specific policy reasons.
	AllowLogin func(context.Context, User) error
	// BeforeRegister can reject registration before account creation.
	BeforeRegister func(context.Context, IdentifierKind, string) error
	// Events publishes safe auth metadata; nil disables standalone observation.
	Events *event.Client
	// Views overrides the built-in browser screens.
	Views ViewRenderer
	// Respond overrides structured HTTP responses.
	Respond ResponseFunc
}

// DefaultOptions returns enabled email, web, and API authentication with bounded lifetimes.
func DefaultOptions() Options {
	return Options{
		Email: true, Registration: true, Web: true, API: true, MFA: MFADisabled,
		Issuer: "Hypercube", WebPrefix: "/auth", APIPrefix: "/api/auth", LoginRedirect: "/",
		SessionLifetime: 2 * time.Hour, RememberLifetime: 30 * 24 * time.Hour,
		AccessLifetime: 15 * time.Minute, RefreshLifetime: 30 * 24 * time.Hour,
		ChallengeLifetime: 10 * time.Minute, RecentLifetime: 5 * time.Minute,
		ResendCooldown: time.Minute, DeliveryTimeout: 10 * time.Second,
		ChallengeAttempts: 5, IdentifierAttempts: 5, IPAttempts: 30, HashConcurrency: 4,
		Clock: time.Now, Providers: map[string]ExternalProvider{},
		ClientIP: func(r *http.Request) string {
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				return r.RemoteAddr
			}
			return host
		},
	}
}

// validate rejects incomplete or inconsistent authentication configuration.
func (o Options) validate() error {
	if o.NewRateLimiter == nil {
		return fmt.Errorf("%w: rate limiter factory required", ErrInvalidInput)
	}
	for _, rule := range o.rateLimitRules() {
		if _, err := rule.policy.Normalize(); err != nil {
			return fmt.Errorf("auth: %s policy: %w", rule.namespace, err)
		}
	}
	for name, value := range map[string]any{"sender": o.Sender, "hasher": o.Hasher, "store": o.Store, "views": o.Views, "access tokens": o.AccessTokens} {
		if value != nil && nilValue(value) {
			return fmt.Errorf("%w: nil %s", ErrInvalidInput, name)
		}
	}
	if o.MFA != MFADisabled && o.MFA != MFAOptional && o.MFA != MFARequired {
		return fmt.Errorf("%w: MFA mode", ErrInvalidInput)
	}
	if o.RequireMFA != nil && o.MFA == MFADisabled {
		return fmt.Errorf("%w: MFA policy requires optional or required mode", ErrInvalidInput)
	}
	if o.Issuer == "" || o.Clock == nil || o.ClientIP == nil {
		return fmt.Errorf("%w: issuer, clock and client IP resolver required", ErrInvalidInput)
	}
	for _, d := range []time.Duration{o.SessionLifetime, o.RememberLifetime, o.AccessLifetime, o.RefreshLifetime, o.ChallengeLifetime, o.RecentLifetime, o.ResendCooldown, o.DeliveryTimeout} {
		if d <= 0 {
			return fmt.Errorf("%w: lifetimes must be positive", ErrInvalidInput)
		}
	}
	if o.AccessLifetime > o.RefreshLifetime || o.ChallengeAttempts < 1 || o.IdentifierAttempts < 1 || o.IPAttempts < 1 || o.HashConcurrency < 1 {
		return fmt.Errorf("%w: invalid limits", ErrInvalidInput)
	}
	if len(o.Keys[o.ActiveKey]) != 32 {
		return fmt.Errorf("%w: active 32-byte authentication key required", ErrInvalidInput)
	}
	for id, key := range o.Keys {
		if id == "" || len(id) > 32 || strings.ContainsAny(id, ".:") || len(key) != 32 {
			return fmt.Errorf("%w: invalid keyring", ErrInvalidInput)
		}
	}
	if (o.Email || o.Phone) && o.Sender == nil {
		return fmt.Errorf("%w: enabled email/phone authentication requires a sender", ErrInvalidInput)
	}
	if sender, ok := o.Sender.(interface{ Validate() error }); ok {
		if e := sender.Validate(); e != nil {
			return e
		}
		if sender, ok := o.Sender.(interface{ ValidateChannels(bool, bool) error }); ok {
			if e := sender.ValidateChannels(o.Email, o.Phone); e != nil {
				return e
			}
		}
	}
	if hasher, ok := o.Hasher.(interface{ Validate() error }); ok {
		if e := hasher.Validate(); e != nil {
			return e
		}
	}
	for _, p := range []string{o.WebPrefix, o.APIPrefix} {
		if !strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || path.Clean(p) != p || strings.ContainsAny(p, "{}?#%\\ \r\n\t") || strings.HasPrefix(p, "//") {
			return fmt.Errorf("%w: route prefix", ErrInvalidInput)
		}
	}
	if o.WebPrefix == o.APIPrefix || strings.HasPrefix(o.WebPrefix, o.APIPrefix+"/") || strings.HasPrefix(o.APIPrefix, o.WebPrefix+"/") {
		return fmt.Errorf("%w: overlapping route prefixes", ErrInvalidInput)
	}
	if !safeRelative(o.LoginRedirect) {
		return fmt.Errorf("%w: login redirect", ErrInvalidInput)
	}
	if len(o.Providers) > 0 {
		u, e := url.Parse(o.BaseURL)
		if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
			return fmt.Errorf("%w: OAuth requires an HTTPS origin BaseURL", ErrInvalidInput)
		}
	}
	for name, p := range o.Providers {
		if name == "" || strings.ContainsAny(name, "/ .{}?#%\\\r\n\t") || nilValue(p) {
			return fmt.Errorf("%w: provider name", ErrInvalidInput)
		}
		if err := p.Validate(); err != nil {
			return fmt.Errorf("provider %s: %w", name, err)
		}
	}
	for _, redirect := range o.MobileRedirects {
		u, e := url.Parse(redirect)
		if e != nil || u.Scheme == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.Scheme == "http" || u.Opaque != "" || !strings.HasPrefix(u.Path, "/") || u.Scheme == "file" || u.Scheme == "data" || u.Scheme == "javascript" || u.Scheme == "https" && u.Host == "" {
			return fmt.Errorf("%w: mobile redirect", ErrInvalidInput)
		}
	}
	return nil
}

// nilValue detects nil values hidden inside interface values.
func nilValue(v any) bool {
	if v == nil {
		return true
	}
	value := reflect.ValueOf(v)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	}
	return false
}

// safeRelative accepts only local absolute-path redirect targets.
func safeRelative(s string) bool {
	u, e := url.Parse(s)
	return e == nil && strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") && !strings.ContainsAny(s, "\\\r\n") && u.Host == "" && u.Scheme == ""
}

// OptionsFromConfig reads only AUTH_* settings and never enables a provider
// merely because a secret happens to be present.
func OptionsFromConfig(c config.Config) (Options, error) {
	o := DefaultOptions()
	for key, dst := range map[string]*bool{"EMAIL": &o.Email, "PHONE": &o.Phone, "REGISTRATION": &o.Registration, "WEB": &o.Web, "API": &o.API, "UI": &o.UI} {
		if v, ok := c.Lookup("AUTH_" + key); ok {
			b, e := strconv.ParseBool(v)
			if e != nil {
				return o, fmt.Errorf("AUTH_%s: %w", key, e)
			}
			*dst = b
		}
	}
	for key, dst := range map[string]*string{"ISSUER": &o.Issuer, "BASE_URL": &o.BaseURL, "WEB_PREFIX": &o.WebPrefix, "API_PREFIX": &o.APIPrefix, "LOGIN_REDIRECT": &o.LoginRedirect, "ACTIVE_KEY": &o.ActiveKey} {
		if v, ok := c.Lookup("AUTH_" + key); ok {
			*dst = v
		}
	}
	if v, ok := c.Lookup("AUTH_MFA"); ok {
		o.MFA = MFAMode(v)
	}
	for key, dst := range map[string]*time.Duration{"SESSION_LIFETIME": &o.SessionLifetime, "REMEMBER_LIFETIME": &o.RememberLifetime, "ACCESS_LIFETIME": &o.AccessLifetime, "REFRESH_LIFETIME": &o.RefreshLifetime, "CHALLENGE_LIFETIME": &o.ChallengeLifetime, "RECENT_LIFETIME": &o.RecentLifetime, "RESEND_COOLDOWN": &o.ResendCooldown, "DELIVERY_TIMEOUT": &o.DeliveryTimeout} {
		if v, ok := c.Lookup("AUTH_" + key); ok {
			d, e := time.ParseDuration(v)
			if e != nil {
				return o, e
			}
			*dst = d
		}
	}
	for key, dst := range map[string]*int{"CHALLENGE_ATTEMPTS": &o.ChallengeAttempts, "IDENTIFIER_ATTEMPTS": &o.IdentifierAttempts, "IP_ATTEMPTS": &o.IPAttempts, "HASH_CONCURRENCY": &o.HashConcurrency} {
		if v, ok := c.Lookup("AUTH_" + key); ok {
			n, e := strconv.Atoi(v)
			if e != nil {
				return o, e
			}
			*dst = n
		}
	}
	o.Keys = map[string][]byte{}
	if v, ok := c.Lookup("AUTH_KEYS"); ok {
		for _, item := range strings.Split(v, ",") {
			id, value, ok := strings.Cut(strings.TrimSpace(item), ":")
			if !ok {
				return o, fmt.Errorf("AUTH_KEYS: expected id:base64")
			}
			key, e := base64.StdEncoding.DecodeString(value)
			if e != nil {
				return o, e
			}
			o.Keys[id] = key
		}
	}
	if o.ActiveKey == "" && len(o.Keys) == 1 {
		for id := range o.Keys {
			o.ActiveKey = id
		}
	}
	lookup := func(k string) string { v, _ := c.Lookup("AUTH_" + k); return v }
	mail := &SMTP{Address: lookup("SMTP_ADDRESS"), Username: lookup("SMTP_USERNAME"), Password: lookup("SMTP_PASSWORD"), From: lookup("MAIL_FROM")}
	sms := &Twilio{AccountSID: lookup("TWILIO_ACCOUNT_SID"), AuthToken: lookup("TWILIO_AUTH_TOKEN"), From: lookup("TWILIO_FROM")}
	if o.Email && (mail.Address == "" || mail.From == "") {
		return o, fmt.Errorf("AUTH_SMTP_ADDRESS and AUTH_MAIL_FROM required")
	}
	if o.Phone && (sms.AccountSID == "" || sms.AuthToken == "" || sms.From == "") {
		return o, fmt.Errorf("Twilio configuration required")
	}
	delivery := Delivery{}
	if o.Email {
		delivery.Email = mail
	}
	if o.Phone {
		delivery.Phone = sms
	}
	o.Sender = delivery
	enabled := map[string]bool{}
	for _, name := range []string{"GOOGLE", "APPLE", "OIDC"} {
		if value, ok := c.Lookup("AUTH_" + name + "_ENABLED"); ok {
			flag, e := strconv.ParseBool(value)
			if e != nil {
				return o, fmt.Errorf("AUTH_%s_ENABLED: %w", name, e)
			}
			enabled[name] = flag
		}
	}
	if lookup("MOBILE_REDIRECTS") != "" {
		o.MobileRedirects = strings.Split(lookup("MOBILE_REDIRECTS"), ",")
	}
	if enabled["GOOGLE"] {
		o.Providers["google"] = Google(lookup("GOOGLE_CLIENT_ID"), lookup("GOOGLE_CLIENT_SECRET"), splitNonempty(lookup("GOOGLE_NATIVE_CLIENT_IDS"))...)
	}
	if enabled["APPLE"] {
		p, e := Apple(AppleOptions{ClientID: lookup("APPLE_CLIENT_ID"), TeamID: lookup("APPLE_TEAM_ID"), KeyID: lookup("APPLE_KEY_ID"), PrivateKey: []byte(lookup("APPLE_PRIVATE_KEY")), NativeClientIDs: splitNonempty(lookup("APPLE_NATIVE_CLIENT_IDS"))})
		if e != nil {
			return o, e
		}
		o.Providers["apple"] = p
	}
	if enabled["OIDC"] {
		o.Providers["oidc"] = &OIDC{Issuer: lookup("OIDC_ISSUER"), ClientID: lookup("OIDC_CLIENT_ID"), ClientSecret: lookup("OIDC_CLIENT_SECRET")}
	}
	return o, nil
}

// splitNonempty splits a comma-separated setting without producing an empty entry.
func splitNonempty(v string) []string {
	if v == "" {
		return nil
	}
	return strings.Split(v, ",")
}
