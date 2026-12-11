package web

import "github.com/go-hypercube/go-hypercube/storage"

// Storage returns the application storage manager shared by all requests/scopes.
func (c *Context) Storage() *storage.Manager { return c.server.application.Storage() }
