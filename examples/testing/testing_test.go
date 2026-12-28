// Package testingexamples demonstrates the public testing helpers in runnable tests.
package testingexamples

import (
	"context"
	"net/http"
	"testing"

	"github.com/go-hypercube/go-hypercube/apptest"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/webtest"
)

// TestApplication demonstrates explicit non-HTTP startup and owned cleanup.
func TestApplication(t *testing.T) {
	h := apptest.New(t, apptest.Options{})
	if err := h.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := h.App.Cache().Set(t.Context(), "message", "hello", 0); err != nil {
		t.Fatal(err)
	}
	// New registered cleanup; an explicit Close is optional and can be repeated.
	if err := h.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// TestHTTP demonstrates preparation, JSON requests, credentials, and response assertions.
func TestHTTP(t *testing.T) {
	h := apptest.New(t, apptest.Options{})
	session, err := h.App.Sessions().Create(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	token, err := session.Save(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	bearer, err := web.BearerSessions(h.App.Sessions())
	if err != nil {
		t.Fatal(err)
	}
	server := web.New(h.App)
	server.API("/api", func(r *web.Router) {
		r.Post("/message", func(c *web.Context) error {
			var input map[string]string
			if err := c.Bind(&input); err != nil {
				return err
			}
			return c.JSON(http.StatusCreated, input)
		}).Middleware(bearer)
	})
	handler := webtest.Prepare(t.Context(), t, server)
	request := webtest.WithBearer(webtest.JSONRequest(t, http.MethodPost, "/api/message", map[string]string{"message": "hello"}), token)
	response := webtest.Do(t, handler, request)
	webtest.AssertStatus(t, response, http.StatusCreated)
	webtest.AssertHeader(t, response, "Content-Type", "application/json; charset=utf-8")
	webtest.AssertJSON(t, response, map[string]string{"message": "hello"})
}

// TestParallelIsolation demonstrates identical storage keys and job names without shared state.
func TestParallelIsolation(t *testing.T) {
	for _, value := range []string{"first", "second"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			cfg := apptest.NewConfig(map[string]string{"TEST_VALUE": value})
			h := apptest.New(t, apptest.Options{})
			if cfg.ReadString("TEST_VALUE") != value {
				t.Fatal("configuration leaked")
			}
			if err := h.App.RegisterJob(exampleJob{}); err != nil {
				t.Fatal(err)
			}
			if err := h.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := h.App.Cache().Set(t.Context(), "same", value, 0); err != nil {
				t.Fatal(err)
			}
			if err := h.App.Dispatch(t.Context(), "same", []byte(value), job.DispatchConfig{}); err != nil {
				t.Fatal(err)
			}
			h.Jobs.AssertDispatchCount(t, "owner", "same", 1)
			if got := string(h.Jobs.Dispatches()[0].Message.Payload); got != value {
				t.Fatalf("payload = %q", got)
			}
			h.Jobs.Reset() // Clears history while leaving the queued message available.
			h.Jobs.AssertTotalDispatchCount(t, 0)
		})
	}
}

// exampleJob deliberately panics if a test starts a worker unexpectedly.
type exampleJob struct{}

// Name deliberately collides between parallel tests.
func (exampleJob) Name() string { return "same" }

// Handle proves recording alone never executes application work.
func (exampleJob) Handle(context.Context, *job.App, []byte) error {
	panic("start a worker only when execution is intended")
}
