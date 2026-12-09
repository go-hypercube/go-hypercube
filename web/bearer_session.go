package web

import (
	"errors"
	"strings"

	"github.com/go-hypercube/go-hypercube/i18n"

	"github.com/go-hypercube/go-hypercube/session"
)

// BearerSessions loads provider-issued session credentials on explicitly selected
// API routes. Auth access tokens must instead use auth.RequireAuth, which attaches
// data after checking the authentication grant.
func BearerSessions(provider *session.Provider) Middleware {
	return func(next Handler) Handler {
		return func(c *Context) error {
			if provider == nil {
				return errors.New("session provider required")
			}
			headers := c.Request.Header.Values("Authorization")
			if len(headers) != 1 {
				return AbortLocalized(401, i18n.Message{ID: "web.session_token_required"})
			}
			fields := strings.Fields(headers[0])
			if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
				return AbortLocalized(401, i18n.Message{ID: "web.invalid_session_token"})
			}
			s, err := provider.Load(c.Request.Context(), fields[1])
			if errors.Is(err, session.ErrNotFound) || errors.Is(err, session.ErrInvalidToken) {
				return AbortLocalized(401, i18n.Message{ID: "web.invalid_session_token"})
			}
			if err != nil {
				return err
			}
			if err = c.UseSession(s); err != nil {
				return err
			}
			if err = next(c); err != nil {
				return err
			}
			if c.sessionResponse != nil {
				return c.sessionResponse.session.commit()
			}
			return nil
		}
	}
}
