package inspect

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/web"
)

// TestDashboardAuthorizationAndSuppression covers every dashboard and API route.
func TestDashboardAuthorizationAndSuppression(t *testing.T) {
	i, _ := New(Options{Redactor: redactTest})
	defer func() {
		if err := i.Close(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	a, err := app.New(&app.Options{Logger: slog.New(i.Handler(slog.NewTextHandler(io.Discard, nil)))})
	if err != nil {
		t.Fatal(err)
	}
	if err := i.Attach(a); err != nil {
		t.Fatal(err)
	}
	s := web.New(a)
	if err := i.Mount(s, "/inspect", nil); err == nil {
		t.Fatal("nil authorization accepted")
	}
	authCalls := 0
	if err := i.Mount(s, "/inspect", func(r *http.Request) bool { authCalls++; return r.Header.Get("X-Inspect-Key") == "allow" }); err != nil {
		t.Fatal(err)
	}
	h, err := s.Handler(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i.Record(t.Context(), Observation{ID: "one", Category: "requests", Title: `<script>alert('secret')</script>`, Status: "started"})
	if err := i.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	before, _ := i.Store().List(t.Context(), Query{})
	for _, path := range []string{"/inspect", "/inspect/", "/inspect/app.js", "/inspect/app.css", "/inspect/api/entries", "/inspect/api/entries/one", "/inspect/api/entries/one/related", "/inspect/api/diagnostics", "/inspect/unknown"} {
		denied := httptest.NewRecorder()
		h.ServeHTTP(denied, httptest.NewRequest(http.MethodGet, path, nil))
		if denied.Code != 403 {
			t.Fatal(path, denied.Code)
		}
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-Inspect-Key", "allow")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if path != "/inspect/unknown" && w.Code != 200 {
			t.Fatal(path, w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cacheable diagnostics", path)
		}
		if path == "/inspect/app.js" && strings.Contains(w.Body.String(), "innerHTML") {
			t.Fatal("unsafe HTML rendering")
		}
	}
	if authCalls != 18 {
		t.Fatal(authCalls)
	}
	if err := i.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, _ := i.Store().List(t.Context(), Query{})
	if len(before.Entries) != len(after.Entries) {
		t.Fatal("self-observation feedback", len(before.Entries), len(after.Entries))
	}
	if err := a.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}
