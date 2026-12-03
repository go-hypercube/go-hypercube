package middleware

import (
	"github.com/go-hypercube/go-hypercube/web"
	"github.com/rs/cors"
)

// CORS adapts rs/cors without changing its origin, credential, or preflight
// policies. Mount before routing so preflights do not require OPTIONS routes.
// Configure origins explicitly; no CORS middleware is installed by default.
func CORS(options cors.Options) web.Middleware {
	return web.FromMiddleware(cors.New(options).Handler)
}
