package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/event"
)

// TestRequestObservationCoversRoutingAndPreviews verifies early errors, missing routes and body ownership.
func TestRequestObservationCoversRoutingAndPreviews(t *testing.T) {
	a, err := app.New(&app.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	var captured []RequestEvent
	_, err = event.Subscribe(a.Events(), event.ListenerOptions{Name: "capture"}, func(_ context.Context, e RequestEvent) error { captured = append(captured, e); return nil })
	if err != nil {
		t.Fatal(err)
	}
	s := New(a)
	s.ObserveRequests(RequestObservationOptions{Headers: true, Bodies: true})
	s.API("", func(r *Router) {
		r.Post("/items/{id}", func(c *Context) error {
			if event.ActivityFrom(c.Request.Context()).ID == "" {
				t.Fatal("no activity")
			}
			_, err := io.Copy(io.Discard, c.Request.Body)
			if err != nil {
				return err
			}
			return c.JSON(201, map[string]string{"password": "response-secret", "ok": "yes"})
		})
	})
	h, err := s.Handler(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/items/7", strings.NewReader(`{"password":"request-secret","ok":"yes"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer header-secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/missing", nil))
	if err := a.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w.Code != 201 || !strings.Contains(w.Body.String(), "response-secret") {
		t.Fatal("response changed", w)
	}
	if len(captured) != 4 {
		t.Fatalf("events %+v", captured)
	}
	e := captured[1]
	if e.Status != 201 || e.Route != "/items/{id}" || strings.Contains(e.RequestBody+e.ResponseBody+e.RequestHeaders, "secret") {
		t.Fatalf("unsafe or missing metadata %+v", e)
	}
	if captured[3].Status != 404 {
		t.Fatal("unmatched route unobserved")
	}
}

// TestRequestAbortRemainsAPanicAndIsObserved verifies connection aborts do not appear successful.
func TestRequestAbortRemainsAPanicAndIsObserved(t *testing.T) {
	a, err := app.New(&app.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	var events []RequestEvent
	_, err = event.Subscribe(a.Events(), event.ListenerOptions{Name: "abort"}, func(_ context.Context, e RequestEvent) error { events = append(events, e); return nil })
	if err != nil {
		t.Fatal(err)
	}
	s := New(a)
	s.API("", func(r *Router) { r.Get("/abort", func(*Context) error { panic(http.ErrAbortHandler) }) })
	h, err := s.Handler(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() != http.ErrAbortHandler {
				t.Error("changed abort panic")
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/abort", nil))
	}()
	if err := a.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[1].Operation.Status != event.Failed || events[1].Error == "" {
		t.Fatalf("abort reported as success %+v", events)
	}
}
