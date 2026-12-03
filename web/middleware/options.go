// Package middleware provides opt-in middleware for Hypercube web servers.
// Mount request transformations and CORS with Server.BeforeRouting; ordinary
// route policy can use Router.Middleware or Route.Middleware.
package middleware

import "errors"

// ErrInvalidOptions identifies middleware configuration rejected at construction.
var ErrInvalidOptions = errors.New("invalid middleware options")
