package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-hypercube/go-hypercube/i18n"

	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/internal/requeststate"
)

// Timeout sets a cooperative request deadline. Work must honor Request.Context();
// no goroutine is started to force a response. If next returns after the deadline,
// an unwritten response becomes 504; an already started response is left intact
// and the deadline error is returned for logging. Its context is canceled at request
// completion, after error rendering and pending session persistence. Invalid
// durations wrap ErrInvalidOptions.
func Timeout(duration time.Duration) (web.Middleware, error) {
	if duration <= 0 {
		return nil, fmt.Errorf("%w: timeout must be positive", ErrInvalidOptions)
	}
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			ctx, cancel := context.WithTimeout(c.Request.Context(), duration)
			if state := requeststate.FromContext(ctx); state != nil {
				state.OnDone(cancel)
			} else {
				defer cancel()
			}
			c.Request = c.Request.WithContext(ctx)
			err := next(c)
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				if !c.ResponseStarted() {
					return web.AbortLocalized(http.StatusGatewayTimeout, i18n.Message{ID: "web.request_timed_out"})
				}
				return errors.Join(err, ctx.Err())
			}
			return err
		}
	}, nil
}
