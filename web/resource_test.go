package web

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/go-hypercube/go-hypercube/resource"
	jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"
	"github.com/stretchr/testify/require"
)

// TestResourceJSON uses the selected server codec after completing explicit projection.
func TestResourceJSON(t *testing.T) {
	codec := &observedCodec{Codec: jsoncodec.Stdlib{}}
	site := testSite(t)
	site.options = append(site.options, WithJSONCodec(codec))
	site.API("/api", func(r *Router) {
		r.Get("/users", func(c *Context) error {
			source := map[string]string{"name": "Ada", "password": "PRIVATE_HASH"}
			doc, err := resource.One(c.Request.Context(), source, func(_ context.Context, user map[string]string) (map[string]string, error) {
				return map[string]string{"name": user["name"]}, nil
			})
			if err != nil {
				return err
			}
			return c.JSON(http.StatusOK, doc)
		})
	})
	w := request(prepare(t, site), http.MethodGet, "/api/users", "", "", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"data":{"name":"Ada"}}`, w.Body.String())
	require.NotContains(t, w.Body.String(), "PRIVATE_HASH")
	require.Equal(t, int32(1), codec.marshals.Load())
}

// TestResourceProjectionFailure leaves the response available for the framework error handler.
func TestResourceProjectionFailure(t *testing.T) {
	site := testSite(t)
	site.API("/api", func(r *Router) {
		r.Get("/users", func(c *Context) error {
			doc, err := resource.Many(c.Request.Context(), []int{1, 2}, func(_ context.Context, id int) (map[string]int, error) {
				if id == 2 {
					return nil, errors.New("PRIVATE_PROJECTION")
				}
				return map[string]int{"id": id}, nil
			})
			if err != nil {
				return err
			}
			return c.JSON(http.StatusOK, doc)
		})
	})
	w := request(prepare(t, site), http.MethodGet, "/api/users", "", "", nil)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.NotContains(t, w.Body.String(), `"data"`)
	require.NotContains(t, w.Body.String(), "PRIVATE_PROJECTION")
}
