package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestMuxGeneratedRedirects preserves ServeMux's path cleaning responses even
// when the cleaned path does not match the request method or any registered route.
func TestMuxGeneratedRedirects(t *testing.T) {
	s := testSite(t)
	s.API("/api", func(r *Router) { r.Post("/users", ok) })
	h := prepare(t, s)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/users", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		for _, path := range []string{"/api//users?q=a%2Fb", "/api/./users", "/api/other/../users", "/api//missing"} {
			t.Run(method+" "+path, func(t *testing.T) {
				want := httptest.NewRecorder()
				mux.ServeHTTP(want, httptest.NewRequest(method, path, nil))
				require.GreaterOrEqual(t, want.Code, 300)
				require.Less(t, want.Code, 400)
				got := request(h, method, path, "", "", nil)
				require.Equal(t, want.Code, got.Code)
				want.Result().Header.Set("Content-Language", "en")
				want.Result().Header.Add("Vary", "Accept-Language")
				require.Equal(t, want.Result().Header, got.Result().Header)
				require.Equal(t, want.Body.String(), got.Body.String())
			})
		}
	}
}
