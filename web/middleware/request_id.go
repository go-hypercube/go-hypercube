package middleware

import (
	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/internal/requeststate"
	"github.com/google/uuid"
)

// RequestID accepts a valid UUID from X-Request-ID or generates one, stores it
// for request logging, and returns it in the response header. IDs only provide
// correlation, not authentication. Mount before routing to cover early responses.
func RequestID() web.Middleware {
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			id, err := uuid.Parse(c.Request.Header.Get("X-Request-ID"))
			if err != nil {
				id = uuid.New()
			}
			ctx, state, created := requeststate.Ensure(c.Request.Context(), c.Request.RemoteAddr)
			if created {
				defer state.Complete()
			}
			c.Request = c.Request.WithContext(ctx)
			state.SetID(id.String())
			c.Response.Header().Set("X-Request-ID", id.String())
			return next(c)
		}
	}
}
