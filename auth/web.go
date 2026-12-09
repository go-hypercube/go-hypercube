package auth

import (
	"errors"
	"net/http"
	"sort"

	"github.com/go-hypercube/go-hypercube/i18n"

	"github.com/go-hypercube/go-hypercube/internal/sqltime"
	"github.com/go-hypercube/go-hypercube/web"
)

type (
	// ResponseFunc customizes structured auth responses.
	ResponseFunc func(*web.Context, int, any) error
	// requestInput contains explicit transport inputs for auth endpoints.
	requestInput struct {
		// Kind selects the requested identifier channel.
		Kind IdentifierKind `json:"kind" schema:"kind"`
		// Value contains the submitted identifier value.
		Value string `json:"value" schema:"value"`
		// Password contains password proof or a replacement password.
		Password string `json:"password" schema:"password"`
		// Remember requests the longer browser grant lifetime.
		Remember bool `json:"remember" schema:"remember"`
		// Challenge identifies a pending authentication flow.
		Challenge string `json:"challenge" schema:"challenge"`
		// Code contains verification proof or a provider authorization code.
		Code string `json:"code" schema:"code"`
		// Recovery selects recovery-code verification instead of TOTP.
		Recovery bool `json:"recovery" schema:"recovery"`
		// ID identifies a resource selected for management.
		ID string `json:"id" schema:"id"`
		// OldID identifies an identifier to replace.
		OldID string `json:"old_id" schema:"old_id"`
		// RefreshToken contains a single-use API refresh credential.
		RefreshToken string `json:"refresh_token" schema:"refresh_token"`
		// ClientID identifies the native provider audience.
		ClientID string `json:"client_id" schema:"client_id"`
		// IDToken contains native provider identity proof.
		IDToken string `json:"id_token" schema:"id_token"`
		// MobileRedirect selects an allowed application callback.
		MobileRedirect string `json:"redirect_uri" schema:"redirect_uri"`
		// MobileChallenge contains the app's S256 PKCE challenge.
		MobileChallenge string `json:"code_challenge" schema:"code_challenge"`
		// Verifier proves possession of the app's PKCE secret.
		Verifier string `json:"code_verifier" schema:"code_verifier"`
	}
)

// RegisterRoutes mounts the configured auth endpoints and browser screens.
func (p *Plugin) RegisterRoutes(root *web.Router) error {
	if p.service == nil {
		return ErrUnavailable
	}
	s := p.service
	mount := func(r *web.Router, guard Guard) {
		name := "auth.web."
		if guard == BearerGuard {
			name = "auth.api."
		}
		add := func(path, action string, protected bool) {
			route := r.Post(path, s.endpoint(guard, action)).Name(name + action)
			if protected {
				route.Middleware(RequireAuth(guard))
			}
		}
		if s.options.Email || s.options.Phone {
			add("/login", "login", false)
			if s.options.Registration {
				add("/register", "register", false)
				add("/register/complete", "register_complete", false)
			}
			add("/password/reset", "reset", false)
			add("/password/reset/complete", "reset_complete", false)
			add("/password/change", "password_change", true)
			add("/password/confirm", "password_confirm", true)
			add("/identifiers/start", "identifier_start", true)
			add("/identifiers/complete", "identifier_complete", true)
			add("/identifiers/remove", "identifier_remove", true)
		}
		add("/mfa/complete", "mfa_complete", false)
		if s.options.MFA != MFADisabled {
			add("/mfa/enroll", "mfa_enroll", false)
			add("/mfa/confirm", "mfa_confirm", false)
			add("/mfa/recovery", "mfa_recovery", true)
			add("/mfa/disable", "mfa_disable", true)
		}
		add("/logout", "logout", true)
		add("/logout/all", "logout_all", true)
		add("/sessions/revoke", "session_revoke", true)
		for path, action := range map[string]string{"/me": "me", "/sessions": "sessions", "/identifiers": "identifiers", "/providers": "providers"} {
			r.Get(path, s.endpoint(guard, action)).Name(name + action).Middleware(RequireAuth(guard))
		}
		if len(s.options.Providers) > 0 {
			add("/providers/unlink", "provider_unlink", true)
			add("/oauth/{provider}", "oauth_start", false)
			add("/oauth/{provider}/link", "oauth_link", true)
		}
		if guard == BearerGuard {
			add("/refresh", "refresh", false)
			if len(s.options.Providers) > 0 {
				add("/oauth/exchange", "oauth_exchange", false)
				add("/native/{provider}", "native_start", false)
				add("/native/{provider}/link", "native_link", true)
				add("/native/complete", "native_complete", false)
			}
		} else {
			r.Get("/csrf", func(c *web.Context) error {
				return s.respond(c, http.StatusOK, map[string]string{"csrf_token": c.CSRFToken()})
			}).Name(name + "csrf")
			if len(s.options.Providers) > 0 {
				r.Get("/oauth/complete", s.completeBrowserOAuth).Name(name + "oauth_complete")
			}
			if s.options.UI {
				r.Get("/login", s.loginPage).Name(name + "login_form")
				if s.options.Registration && (s.options.Email || s.options.Phone) {
					r.Get("/register", s.registrationPage).Name(name + "register_form")
				}
				if s.options.Email || s.options.Phone {
					r.Get("/password/reset", s.resetPage).Name(name + "reset_form")
				}
				r.Get("/account", s.accountPage).Name(name + "account").Middleware(RequireAuth(SessionGuard))
			}
		}
	}
	if s.options.Web {
		root.Web(func(r *web.Router) { r.Group(s.options.WebPrefix, func(r *web.Router) { mount(r, SessionGuard) }) })
	}
	if s.options.API {
		root.API(s.options.APIPrefix, func(r *web.Router) { mount(r, BearerGuard) })
	}
	if len(s.options.Providers) > 0 {
		root.API(s.options.APIPrefix+"/callbacks", func(r *web.Router) {
			r.Get("/{provider}", s.oauthCallback).Name("auth.callback.get")
			r.Post("/{provider}", s.oauthCallback).Name("auth.callback.post")
		})
	}
	return nil
}

// endpoint dispatches an auth action through the selected transport guard.
func (s *Service) endpoint(guard Guard, action string) web.Handler {
	return func(c *web.Context) error {
		b := viewBuilder{c: c}
		c.Response.Header().Set("Cache-Control", "no-store")
		c.Response.Header().Set("Referrer-Policy", "no-referrer")
		var input requestInput
		if c.Request.Method != http.MethodGet {
			if e := c.Bind(&input); e != nil {
				return e
			}
		}
		if input.Kind == "" {
			if s.options.Email {
				input.Kind = Email
			} else {
				input.Kind = Phone
			}
		}
		options := LoginOptions{guard, input.Remember, s.options.ClientIP(c.Request)}
		p, authenticated := Current(c.Request.Context())
		if !authenticated && (action == "mfa_enroll" || action == "mfa_confirm") {
			var e error
			p, e = s.requestPrincipal(c, guard)
			authenticated = e == nil
			if e != nil && !errors.Is(e, ErrUnauthenticated) {
				return s.respondError(c, guard, e)
			}
		}
		var principalPointer *Principal
		if authenticated {
			principalPointer = &p
		}
		ctx := c.Request.Context()
		var data any
		var e error
		switch action {
		case "login":
			data, e = s.Login(ctx, input.Kind, input.Value, input.Password, options)
		case "register":
			var token string
			token, e = s.BeginRegistration(ctx, input.Kind, input.Value, options.IP)
			data = Result{Challenge: token, Next: "register_complete", ExpiresAt: sqltime.Pointer(s.now().Add(s.options.ChallengeLifetime))}
		case "register_complete":
			data, e = s.CompleteRegistration(ctx, input.Challenge, input.Code, input.Password, options)
		case "reset":
			var token string
			token, e = s.BeginPasswordReset(ctx, input.Kind, input.Value, options.IP)
			data = Result{Challenge: token, Next: "reset_complete", ExpiresAt: sqltime.Pointer(s.now().Add(s.options.ChallengeLifetime))}
		case "reset_complete":
			e = s.ResetPassword(ctx, input.Challenge, input.Code, input.Password)
		case "mfa_complete":
			data, e = s.CompleteMFA(ctx, input.Challenge, input.Code, input.Recovery)
		case "mfa_enroll":
			data, e = s.BeginMFAEnrollment(ctx, principalPointer, input.Challenge)
			if e == nil && guard == SessionGuard && s.options.UI {
				return s.enrollmentPage(c, data.(Enrollment), input.Challenge)
			}
		case "mfa_confirm":
			data, e = s.ConfirmMFAEnrollment(ctx, principalPointer, input.Challenge, input.Code)
		case "mfa_recovery":
			data, e = s.RegenerateRecoveryCodes(ctx, p)
		case "mfa_disable":
			e = s.DisableMFA(ctx, p)
		case "refresh":
			data, e = s.Refresh(ctx, input.RefreshToken)
		case "logout":
			e = s.Logout(ctx, p)
			if e == nil && guard == SessionGuard {
				session, _ := c.Session()
				e = session.Invalidate(c.Request.Context())
			}
		case "logout_all":
			e = s.LogoutEverywhere(ctx, p)
			if e == nil && guard == SessionGuard {
				session, _ := c.Session()
				e = session.Invalidate(c.Request.Context())
			}
		case "session_revoke":
			e = s.RevokeSession(ctx, p, input.ID)
		case "sessions":
			data, e = s.Sessions(ctx, p)
		case "identifiers":
			data, e = s.Identifiers(ctx, p.UserID)
		case "me":
			data, e = s.User(ctx, p.UserID)
		case "password_change":
			e = s.ChangePassword(ctx, p, input.Password)
		case "password_confirm":
			data, e = s.ConfirmPassword(ctx, p, input.Password, input.Code)
		case "identifier_start":
			var token string
			token, e = s.BeginIdentifierChange(ctx, p, input.Kind, input.Value, input.OldID)
			data = Result{Challenge: token, Next: "identifier_complete", ExpiresAt: sqltime.Pointer(s.now().Add(s.options.ChallengeLifetime))}
		case "identifier_complete":
			e = s.CompleteIdentifierChange(ctx, p, input.Challenge, input.Code)
		case "identifier_remove":
			e = s.RemoveIdentifier(ctx, p, input.ID)
		case "providers":
			data, e = s.ExternalAccounts(ctx, p)
		case "provider_unlink":
			e = s.Unlink(ctx, p, input.ID)
		case "oauth_start", "oauth_link":
			var linkTo *Principal
			if action == "oauth_link" {
				linkTo = &p
			}
			binding := ""
			if guard == SessionGuard {
				binding, e = s.browserBinding(c, true)
				if e != nil {
					break
				}
			}
			var start OAuthStart
			start, e = s.BeginOAuth(ctx, c.Param("provider"), OAuthOptions{Login: options, BrowserBinding: binding, MobileRedirect: input.MobileRedirect, MobileChallenge: input.MobileChallenge, LinkTo: linkTo})
			if e == nil && guard == SessionGuard {
				if s.options.UI {
					// Commit a document before leaving the origin: Chromium applies
					// the submitting form's form-action policy to HTTP redirects.
					c.Response.Header().Set("Refresh", "0;url="+start.URL)
					return b.render(s, 200, ViewData{Title: b.text("auth.ui.continue_signing_in"), Links: []ViewLink{{b.text("auth.ui.continue_to_provider"), start.URL}}})
				}
				return c.Redirect(http.StatusSeeOther, start.URL)
			}
			data = start
		case "oauth_exchange":
			data, e = s.CompleteOAuth(ctx, input.Code, "", input.Verifier)
		case "native_start", "native_link":
			var linkTo *Principal
			if action == "native_link" {
				linkTo = &p
			}
			data, e = s.BeginNative(ctx, c.Param("provider"), input.ClientID, options.IP, linkTo)
		case "native_complete":
			data, e = s.CompleteNative(ctx, input.Challenge, input.IDToken, input.Code)
		default:
			return web.AbortLocalized(404, i18n.Message{ID: "web.not_found"})
		}
		if e != nil {
			return s.respondError(c, guard, e)
		}
		if result, ok := data.(Result); ok {
			return s.respondResult(c, guard, result)
		}
		if result, ok := data.(EnrollmentResult); ok {
			if result.Principal != nil && guard == SessionGuard {
				if e = s.establishSession(c, result.Result); e != nil {
					return e
				}
			}
			if guard == SessionGuard && s.options.UI {
				return b.render(s, 200, ViewData{Title: b.text("auth.ui.save_recovery_codes"), Notice: b.text("auth.ui.recovery_codes_notice"), Codes: result.RecoveryCodes, Links: []ViewLink{{b.text("auth.ui.continue"), s.options.LoginRedirect}}})
			}
		}
		if codes, ok := data.([]string); ok && guard == SessionGuard && s.options.UI {
			return b.render(s, 200, ViewData{Title: b.text("auth.ui.save_recovery_codes"), Codes: codes, Links: []ViewLink{{b.text("auth.ui.account"), s.options.WebPrefix + "/account"}}})
		}
		if guard == SessionGuard && s.options.UI && c.Request.Method != http.MethodGet {
			return b.render(s, 200, ViewData{Title: b.text("auth.ui.done"), Notice: b.text("auth.ui.request_complete"), Links: []ViewLink{{b.text("auth.ui.account"), s.options.WebPrefix + "/account"}, {b.text("auth.ui.sign_in"), s.options.WebPrefix + "/login"}}})
		}
		if data == nil {
			data = map[string]bool{"ok": true}
		}
		return s.respond(c, 200, data)
	}
}

// respond writes a structured auth response with no-store caching policy.
func (s *Service) respond(c *web.Context, status int, data any) error {
	c.Response.Header().Set("Cache-Control", "no-store")
	if s.options.Respond != nil {
		return s.options.Respond(c, status, data)
	}
	return c.JSON(status, data)
}

// respondError maps auth errors to transport-appropriate responses.
func (s *Service) respondError(c *web.Context, guard Guard, e error) error {
	b := viewBuilder{c: c}
	status, code, messageID := 500, "unavailable", "auth.error.unavailable"
	switch {
	case errors.Is(e, ErrInvalidCredentials):
		status, code, messageID = 401, "invalid_credentials", "auth.error.invalid_credentials"
	case errors.Is(e, ErrUnauthenticated):
		status, code, messageID = 401, "unauthenticated", "auth.error.unauthenticated"
	case errors.Is(e, ErrInvalidChallenge):
		status, code, messageID = 400, "invalid_challenge", "auth.error.invalid_challenge"
	case errors.Is(e, ErrRateLimited):
		status, code, messageID = 429, "rate_limited", "auth.error.rate_limited"
		c.Response.Header().Set("Retry-After", "60")
	case errors.Is(e, ErrForbidden):
		status, code, messageID = 403, "forbidden", "auth.error.forbidden"
	case errors.Is(e, ErrLastMethod):
		status, code, messageID = 409, "last_login_method", "auth.error.last_login_method"
	case errors.Is(e, ErrConflict):
		status, code, messageID = 409, "conflict", "auth.error.conflict"
	case errors.Is(e, ErrInvalidInput):
		status, code, messageID = 422, "invalid_input", "auth.error.invalid_input"
	case errors.Is(e, ErrDisabled), errors.Is(e, ErrNotFound):
		status, code, messageID = 404, "not_found", "auth.error.not_found"
	}
	message, translationErr := c.T(i18n.Message{ID: messageID})
	if translationErr != nil {
		return translationErr
	}
	if guard == SessionGuard && s.options.UI && s.options.Respond == nil {
		return b.render(s, status, ViewData{Title: b.text("auth.ui.unable_to_continue"), Notice: message, Links: []ViewLink{{b.text("auth.ui.sign_in"), s.options.WebPrefix + "/login"}, {b.text("auth.ui.account"), s.options.WebPrefix + "/account"}}})
	}
	return s.respond(c, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

// establishSession persists the authenticated grant under a fresh browser token.
func (s *Service) establishSession(c *web.Context, result Result) error {
	if result.Principal == nil || result.Tokens != nil || result.Next == "linked" {
		return nil
	}
	session, e := c.Session()
	if e != nil {
		return e
	}
	if result.ExpiresAt == nil {
		return ErrInvalidInput
	}
	session.Put("auth.grant", result.Principal.SessionID)
	session.SetDeadline(*result.ExpiresAt)
	return session.Renew(c.Request.Context())
}

// respondResult establishes browser state or returns the API authentication result.
func (s *Service) respondResult(c *web.Context, guard Guard, result Result) error {
	if guard == SessionGuard {
		if e := s.establishSession(c, result); e != nil {
			return e
		}
		if s.options.UI {
			if result.Next != "" && result.Next != "linked" {
				return s.challengePage(c, result)
			}
			return c.Redirect(http.StatusSeeOther, s.options.LoginRedirect)
		}
	}
	return s.respond(c, 200, result)
}

// browserBinding loads or creates proof binding OAuth to the initiating browser.
func (s *Service) browserBinding(c *web.Context, create bool) (string, error) {
	session, e := c.Session()
	if e != nil {
		return "", e
	}
	binding, _ := session.Get("auth.oauth_binding")
	if binding == "" && create {
		binding, e = randomToken()
		if e != nil {
			return "", e
		}
		session.Put("auth.oauth_binding", binding)
	}
	if binding == "" {
		return "", ErrInvalidChallenge
	}
	grant, _ := session.Get("auth.grant")
	return binding + ":" + grant, nil
}

// oauthCallback captures a cross-site provider callback before bound completion.
func (s *Service) oauthCallback(c *web.Context) error {
	c.Response.Header().Set("Cache-Control", "no-store")
	c.Response.Header().Set("Referrer-Policy", "no-referrer")
	values := c.Request.URL.Query()
	if c.Request.Method == http.MethodPost {
		if e := c.Request.ParseForm(); e != nil {
			return web.AbortLocalized(400, i18n.Message{ID: "web.invalid_callback"})
		}
		values = c.Request.PostForm
	}
	for _, key := range []string{"state", "code"} {
		if len(values[key]) != 1 {
			return s.respondError(c, BearerGuard, ErrInvalidChallenge)
		}
	}
	if values.Get("error") != "" {
		return s.respondError(c, BearerGuard, ErrInvalidCredentials)
	}
	target, e := s.CaptureOAuth(c.Request.Context(), c.Param("provider"), values.Get("state"), values.Get("code"))
	if e != nil {
		return s.respondError(c, BearerGuard, e)
	}
	return c.Redirect(http.StatusSeeOther, target)
}

// completeBrowserOAuth finishes OAuth only for the bound browser session.
func (s *Service) completeBrowserOAuth(c *web.Context) error {
	c.Response.Header().Set("Referrer-Policy", "no-referrer")
	c.Response.Header().Set("Cache-Control", "no-store")
	binding, e := s.browserBinding(c, false)
	if e != nil {
		return s.respondError(c, SessionGuard, e)
	}
	result, e := s.CompleteOAuth(c.Request.Context(), c.Query("code"), binding, "")
	if e != nil {
		return s.respondError(c, SessionGuard, e)
	}
	return s.respondResult(c, SessionGuard, result)
}

// providerNames lists configured provider names in display order.
func (s *Service) providerNames() []string {
	names := make([]string, 0, len(s.options.Providers))
	for name := range s.options.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
