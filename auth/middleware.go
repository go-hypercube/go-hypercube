package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-hypercube/go-hypercube/i18n"

	"github.com/go-hypercube/go-hypercube/web"
)

// requestPrincipal authenticates the selected guard and attaches API session data.
func (s *Service) requestPrincipal(c *web.Context, guard Guard) (Principal, error) {
	switch guard {
	case SessionGuard:
		session, e := c.Session()
		if e != nil {
			return Principal{}, e
		}
		id, _ := session.Get("auth.grant")
		if id == "" {
			return Principal{}, ErrUnauthenticated
		}
		return s.AuthenticateSession(c.Request.Context(), id)
	case BearerGuard:
		headers := c.Request.Header.Values("Authorization")
		if len(headers) != 1 {
			return Principal{}, ErrUnauthenticated
		}
		parts := strings.Fields(headers[0])
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			return Principal{}, ErrUnauthenticated
		}
		p, err := s.AuthenticateToken(c.Request.Context(), parts[1])
		if err != nil {
			return Principal{}, err
		}
		if _, err = c.Session(); errors.Is(err, web.ErrSessionUnavailable) {
			data, loadErr := s.SessionData(c.Request.Context(), p)
			if loadErr != nil {
				return Principal{}, loadErr
			}
			if err = c.UseSession(data); err != nil {
				return Principal{}, err
			}
		}
		return p, nil
	default:
		return Principal{}, ErrInvalidInput
	}
}

// Load attaches a principal when credentials are present; anonymous requests continue.
func Load(guard Guard) web.Middleware {
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			service := web.Resolve[*Service](c)
			p, e := service.requestPrincipal(c, guard)
			if errors.Is(e, ErrUnauthenticated) {
				return next(c)
			}
			if e != nil {
				return service.respondError(c, guard, e)
			}
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), principalKey{}, p))
			return next(c)
		}
	}
}

// RequireAuth requires an active authenticated grant for the selected guard.
func RequireAuth(guard Guard) web.Middleware {
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			service := web.Resolve[*Service](c)
			p, e := service.requestPrincipal(c, guard)
			if e != nil {
				if errors.Is(e, ErrUnauthenticated) && guard == SessionGuard && service.options.UI {
					return c.Redirect(http.StatusSeeOther, service.options.WebPrefix+"/login")
				}
				return service.respondError(c, guard, e)
			}
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), principalKey{}, p))
			return next(c)
		}
	}
}

// Guest allows anonymous requests and redirects or rejects authenticated requests.
func Guest(guard Guard) web.Middleware {
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			service := web.Resolve[*Service](c)
			_, e := service.requestPrincipal(c, guard)
			if errors.Is(e, ErrUnauthenticated) {
				return next(c)
			}
			if e != nil {
				return service.respondError(c, guard, e)
			}
			if guard == SessionGuard {
				return c.Redirect(http.StatusSeeOther, service.options.LoginRedirect)
			}
			return service.respondError(c, guard, ErrForbidden)
		}
	}
}

// RequireVerified requires a previously loaded principal with a verified identifier.
func RequireVerified(kind IdentifierKind) web.Middleware {
	return requirement(func(c *web.Context, s *Service, p Principal) error {
		return s.RequireVerified(c.Request.Context(), p, kind)
	})
}

// RequireMFA requires a previously loaded principal with completed MFA.
func RequireMFA() web.Middleware {
	return requirement(func(_ *web.Context, _ *Service, p Principal) error {
		if p.MFAVerifiedAt == nil {
			return ErrForbidden
		}
		return nil
	})
}

// RequireRecentAuth requires a previously loaded principal to have authenticated recently.
func RequireRecentAuth() web.Middleware {
	return requirement(func(c *web.Context, s *Service, p Principal) error { return s.CheckRecent(c.Request.Context(), p) })
}

// requirement adapts a principal check to route middleware.
func requirement(check func(*web.Context, *Service, Principal) error) web.Middleware {
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			p, ok := Current(c.Request.Context())
			if !ok {
				return web.AbortLocalized(401, i18n.Message{ID: "auth.error.authentication_required"})
			}
			service := web.Resolve[*Service](c)
			if e := check(c, service, p); e != nil {
				return web.AbortLocalized(403, i18n.Message{ID: "auth.error.verification_required"})
			}
			return next(c)
		}
	}
}
