package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-hypercube/go-hypercube/health"
)

// Health registers stateless live and ready probes under prefix. Details are
// registered only with an authentication-and-authorization callback. That callback
// must honor Request.Context and must not write a response. Global and early
// middleware still apply; scope dependency-using policy to business routes.
func (s *Server) Health(prefix string, authorize func(*Context) error) *Server {
	s.API(prefix, func(r *Router) {
		r.Get("/live", func(c *Context) error { return healthResponse(c, s.application.Liveness(), false) })
		r.Get("/ready", func(c *Context) error { return healthResponse(c, s.application.Readiness(c.Request.Context()), false) })
		if authorize != nil {
			r.Get("/details", func(c *Context) error {
				c.Response.Header().Set("Cache-Control", "no-store")
				if status := authorizeHealth(c, authorize); status != 0 {
					return c.JSON(status, map[string]string{"message": http.StatusText(status)})
				}
				return healthResponse(c, s.application.Readiness(c.Request.Context()), true)
			})
		}
	})
	return s
}

// healthDetail projects a check without exposing collaborator data.
type healthDetail struct {
	// Name is the operator-selected diagnostic label.
	Name string `json:"name"`
	// Status describes the check's readiness contribution.
	Status health.Status `json:"status"`
	// DurationMS is the callback duration in milliseconds.
	DurationMS int64 `json:"duration_ms"`
	// Code is a fixed safe outcome code.
	Code string `json:"code"`
}

// healthResponse renders only the selected, safe view of a report.
func healthResponse(c *Context, report health.Report, details bool) error {
	c.Response.Header().Set("Cache-Control", "no-store")
	status := http.StatusOK
	if report.Status == health.Unavailable {
		status = http.StatusServiceUnavailable
	}
	payload := map[string]any{"status": report.Status}
	if details {
		if report.Reason != "" {
			payload["reason"] = report.Reason
		}
		checks := make([]healthDetail, 0, len(report.Checks))
		for _, v := range report.Checks {
			checks = append(checks, healthDetail{Name: v.Name, Status: v.Status, DurationMS: v.Duration.Milliseconds(), Code: v.Code})
		}
		payload["checks"] = checks
	}
	return c.JSON(status, payload)
}

// authorizeHealth bounds authorization and contains collaborator panics and errors.
// It restores the original request before rendering any denial.
func authorizeHealth(c *Context, authorize func(*Context) error) (status int) {
	request := c.Request
	ctx, cancel := context.WithTimeout(request.Context(), 2*time.Second)
	defer cancel()
	defer func() {
		c.Request = request
		if recover() != nil {
			status = http.StatusInternalServerError
		}
		if ctx.Err() != nil {
			status = http.StatusServiceUnavailable
		}
	}()
	c.Request = request.WithContext(ctx)
	err := authorize(c)
	if err == nil {
		return 0
	}
	var he *HTTPError
	if errors.As(err, &he) && (he.Status == 401 || he.Status == 403) {
		return he.Status
	}
	return http.StatusForbidden
}
