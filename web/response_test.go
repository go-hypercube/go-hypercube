package web

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"
	"github.com/go-hypercube/go-hypercube/web/codec/json/gojson"
	"github.com/go-hypercube/go-hypercube/web/codec/json/sonic"
	"github.com/go-hypercube/go-hypercube/web/render"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// observedCodec records which server performs each JSON operation.
type observedCodec struct {
	// Codec supplies the selected backend implementation.
	jsoncodec.Codec
	// marshals counts ordinary JSON encoding operations.
	marshals atomic.Int32
	// decoders counts request decoder creation.
	decoders atomic.Int32
	// indents counts indented encoding operations.
	indents atomic.Int32
	// encoders counts streaming encoder creation for PureJSON.
	encoders atomic.Int32
}

// Marshal records response encoding before delegating to the backend.
func (c *observedCodec) Marshal(value any) ([]byte, error) {
	c.marshals.Add(1)
	return c.Codec.Marshal(value)
}

// NewDecoder records request binding before creating its decoder.
func (c *observedCodec) NewDecoder(r io.Reader) jsoncodec.Decoder {
	c.decoders.Add(1)
	return c.Codec.NewDecoder(r)
}

// MarshalIndent records indented response encoding.
func (c *observedCodec) MarshalIndent(value any, prefix, indent string) ([]byte, error) {
	c.indents.Add(1)
	return c.Codec.MarshalIndent(value, prefix, indent)
}

// NewEncoder records encoder creation for responses with custom escaping.
func (c *observedCodec) NewEncoder(w io.Writer) jsoncodec.Encoder {
	c.encoders.Add(1)
	return c.Codec.NewEncoder(w)
}

// TestServerJSONCodecsAreIndependent verifies concurrent servers retain their own codecs.
func TestServerJSONCodecsAreIndependent(t *testing.T) {
	backends := []struct {
		name  string
		codec jsoncodec.Codec
	}{
		{"stdlib", jsoncodec.Stdlib{}}, {"gojson", gojson.New()},
	}
	sonicCodec, err := sonic.New()
	if !errors.Is(err, sonic.ErrUnsupported) {
		require.NoError(t, err)
		backends = append(backends, struct {
			name  string
			codec jsoncodec.Codec
		}{"sonic", sonicCodec})
	}
	for _, backend := range backends {
		t.Run(backend.name, func(t *testing.T) {
			codec := &observedCodec{Codec: backend.codec}
			s := testSite(t)
			s.options = append(s.options, WithJSONCodec(codec), func(o *Options) { o.MaxBodyBytes = 64 })
			s.API("/api", func(r *Router) {
				r.Post("/users", func(c *Context) error {
					var value struct {
						Name string `json:"name"`
					}
					if err := c.Bind(&value); err != nil {
						return err
					}
					return c.JSON(http.StatusCreated, value)
				})
				r.Get("/failure", func(c *Context) error { return c.JSON(200, make(chan int)) })
				r.Get("/variants", func(c *Context) error {
					switch c.Query("kind") {
					case "indent":
						return c.IndentedJSON(200, "Ada")
					case "pure":
						return c.PureJSON(200, "Ada")
					case "ascii":
						return c.ASCIIJSON(200, "é😀")
					default:
						return c.JSONP(200, "done", "Ada")
					}
				})
			})
			h := prepare(t, s)
			t.Parallel()
			t.Cleanup(func() {
				require.Positive(t, codec.marshals.Load())
				require.Positive(t, codec.decoders.Load())
				require.Positive(t, codec.indents.Load())
				require.Positive(t, codec.encoders.Load())
			})
			for _, kind := range []string{"indent", "pure", "ascii", "jsonp"} {
				t.Run(kind, func(t *testing.T) {
					t.Parallel()
					w := request(h, "GET", "/api/variants?kind="+kind, "", "", nil)
					require.Equal(t, 200, w.Code, w.Body.String())
				})
			}
			for _, tc := range []struct {
				body   string
				status int
			}{
				{`{"name":"Ada"}`, 201},
				{`{"unknown":1}`, 400},
				{`{} {}`, 400},
				{`{`, 400},
				{`{"name":"` + strings.Repeat("x", 70) + `"}`, 413},
				{`{"name":"Ada"}` + strings.Repeat(" ", 70), 413},
			} {
				t.Run(tc.body, func(t *testing.T) {
					t.Parallel()
					w := request(h, "POST", "/api/users", tc.body, "application/json", nil)
					require.Equal(t, tc.status, w.Code, w.Body.String())
					require.Equal(t, "application/json; charset=utf-8", w.Header().Get("Content-Type"))
					if tc.status == 201 {
						require.JSONEq(t, `{"name":"Ada"}`, w.Body.String())
					}
				})
			}
			t.Run("error responses", func(t *testing.T) {
				t.Parallel()
				w := request(h, "GET", "/api/failure", "", "", nil)
				require.Equal(t, 500, w.Code)
				require.JSONEq(t, `{"message":"Internal Server Error"}`, w.Body.String())
			})
		})
	}
}

// TestNilJSONCodecFailsPreparation rejects nil interfaces and typed nil implementations.
func TestNilJSONCodecFailsPreparation(t *testing.T) {
	for _, codec := range []jsoncodec.Codec{nil, (*observedCodec)(nil)} {
		s := testSite(t)
		s.options = append(s.options, WithJSONCodec(codec))
		_, err := s.Handler(t.Context())
		require.ErrorContains(t, err, "JSON codec is required")
	}
}

// failedJSONCodec injects response encoding failures while retaining decoder support.
type failedJSONCodec struct {
	// Codec supplies all operations except Marshal.
	jsoncodec.Codec
}

// Marshal fails even for framework-generated error payloads.
func (failedJSONCodec) Marshal(any) ([]byte, error) { return nil, errResponseIO }

// errResponseIO identifies injected codec, renderer, and transport failures.
var errResponseIO = errors.New("test response failure")

// TestBrokenJSONCodecUsesPlainTextError verifies the codec-independent 500 fallback.
func TestBrokenJSONCodecUsesPlainTextError(t *testing.T) {
	s := testSite(t)
	s.options = append(s.options, WithJSONCodec(failedJSONCodec{jsoncodec.Stdlib{}}))
	s.API("/api", func(r *Router) {
		r.Get("/failure", func(c *Context) error {
			c.Response.Header().Set("Content-Length", "999")
			c.Response.Header().Set("Content-Disposition", "attachment")
			return c.JSON(201, map[string]string{"name": "Ada"})
		})
	})
	w := request(prepare(t, s), "GET", "/api/failure", "", "", nil)
	require.Equal(t, 500, w.Code)
	require.Equal(t, "text/plain; charset=utf-8", w.Header().Get("Content-Type"))
	require.Equal(t, "Internal Server Error", w.Body.String())
	require.Empty(t, w.Header().Get("Content-Length"))
	require.Empty(t, w.Header().Get("Content-Disposition"))
}

// rendererProbe observes header-only handling and failures around the first write.
type rendererProbe struct {
	// executed records whether the payload was consumed.
	executed bool
	// body is an optional prefix written before err is returned.
	body string
	// err is the final render result.
	err error
}

// WriteHeaders supplies representation metadata without consuming its body.
func (*rendererProbe) WriteHeaders(h http.Header) {
	h.Set("Content-Type", "custom/type")
	h.Set("Content-Length", "7")
}

// Render records execution and optionally writes a prefix before returning an error.
func (r *rendererProbe) Render(w io.Writer) error {
	r.executed = true
	if r.body != "" {
		if _, err := io.WriteString(w, r.body); err != nil {
			return err
		}
	}
	return r.err
}

// TestRenderHeadersWithoutConsumingBody checks HEAD and statuses that prohibit payloads.
func TestRenderHeadersWithoutConsumingBody(t *testing.T) {
	for _, tc := range []struct {
		method string
		status int
	}{
		{"HEAD", 200}, {"GET", http.StatusNoContent}, {"GET", http.StatusResetContent}, {"GET", http.StatusNotModified}, {"GET", http.StatusEarlyHints},
	} {
		r := &rendererProbe{body: "payload"}
		w := httptest.NewRecorder()
		c := &Context{Request: httptest.NewRequest(tc.method, "/", nil), Response: w}
		require.NoError(t, c.Render(tc.status, r))
		require.False(t, r.executed)
		require.Equal(t, tc.status, w.Code)
		require.Empty(t, w.Body.String())
		if tc.method == "HEAD" || tc.status == http.StatusNotModified {
			require.Equal(t, "7", w.Header().Get("Content-Length"))
		} else {
			require.Empty(t, w.Header().Get("Content-Length"))
		}
	}
}

// failedResponseWriter accepts headers but fails body writes.
type failedResponseWriter struct {
	// ResponseRecorder retains the status selected before the body failure.
	*httptest.ResponseRecorder
}

// Write injects a transport failure after headers have been committed.
func (failedResponseWriter) Write([]byte) (int, error) { return 0, errResponseIO }

// TestRenderDefersStatusAndReturnsErrors verifies status ownership and error propagation.
func TestRenderDefersStatusAndReturnsErrors(t *testing.T) {
	w := httptest.NewRecorder()
	c := &Context{Request: httptest.NewRequest(http.MethodGet, "/", nil), Response: w}
	r := &rendererProbe{err: errResponseIO}
	require.ErrorIs(t, c.Render(201, r), errResponseIO)
	require.False(t, w.Flushed)
	require.Empty(t, w.Body.String())
	// A replacement status remains possible after encoding failed.
	w.WriteHeader(http.StatusInternalServerError)
	require.Equal(t, 500, w.Code)
	w = httptest.NewRecorder()
	c.Response = w
	require.NoError(t, c.Render(202, render.Text{}))
	require.Equal(t, 202, w.Code)
	w = httptest.NewRecorder()
	c.Response = failedResponseWriter{w}
	require.ErrorIs(t, c.Text(201, "payload"), errResponseIO)
	for _, r := range []render.Renderer{nil, (*rendererProbe)(nil)} {
		require.Error(t, c.Render(200, r))
	}
	require.Error(t, c.Render(0, render.Text{}))
	require.Error(t, c.Render(1000, render.Text{}))
}

// responseErrorReader injects an error during response streaming.
type responseErrorReader struct{}

// Read fails without producing bytes.
func (responseErrorReader) Read([]byte) (int, error) { return 0, errResponseIO }

// TestReaderErrorsAndPartialCustomResponses distinguishes unwritten and partial failures.
func TestReaderErrorsAndPartialCustomResponses(t *testing.T) {
	s := testSite(t)
	s.API("/api", func(r *Router) {
		r.Get("/before", func(c *Context) error {
			return c.DataFromReader(201, 99, "old/type", responseErrorReader{}, map[string]string{"Content-Disposition": "attachment"})
		})
		r.Get("/after", func(c *Context) error {
			return c.DataFromReader(202, -1, "text/plain", io.MultiReader(strings.NewReader("prefix"), responseErrorReader{}), nil)
		})
		r.Get("/custom", func(c *Context) error { return c.Render(202, &rendererProbe{body: "partial", err: errResponseIO}) })
		r.Get("/empty", func(c *Context) error { return c.DataFromReader(201, -1, "text/plain", strings.NewReader(""), nil) })
	})
	h := prepare(t, s)
	w := request(h, "GET", "/api/before", "", "", nil)
	require.Equal(t, 500, w.Code)
	require.Equal(t, "application/json; charset=utf-8", w.Header().Get("Content-Type"))
	require.Empty(t, w.Header().Get("Content-Length"))
	require.Empty(t, w.Header().Get("Content-Disposition"))
	for path, body := range map[string]string{"/api/after": "prefix", "/api/custom": "partial"} {
		w = request(h, "GET", path, "", "", nil)
		require.Equal(t, 202, w.Code)
		require.Equal(t, body, w.Body.String())
	}
	w = request(h, "GET", "/api/empty", "", "", nil)
	require.Equal(t, 201, w.Code)
	require.Empty(t, w.Body.String())
	w = request(h, "HEAD", "/api/before", "", "", nil)
	require.Equal(t, 201, w.Code)
	require.Equal(t, "99", w.Header().Get("Content-Length"))
	require.Empty(t, w.Body.String())
}

// TestResponseFormatHelpers verifies every context helper reaches the render pipeline.
func TestResponseFormatHelpers(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		handler    Handler
	}{
		{"indent", "application/json; charset=utf-8", func(c *Context) error { return c.IndentedJSON(201, map[string]int{"n": 1}) }},
		{"pure", "application/json; charset=utf-8", func(c *Context) error { return c.PureJSON(201, "<Ada>") }},
		{"ascii", "application/json; charset=utf-8", func(c *Context) error { return c.ASCIIJSON(201, "é😀") }},
		{"jsonp", "application/javascript; charset=utf-8", func(c *Context) error { return c.JSONP(201, "done", 42) }},
		{"xml", "application/xml; charset=utf-8", func(c *Context) error { return c.XML(201, "Ada") }},
		{"yaml", "application/yaml; charset=utf-8", func(c *Context) error { return c.YAML(201, map[string]string{"name": "Ada"}) }},
		{"toml", "application/toml; charset=utf-8", func(c *Context) error { return c.TOML(201, map[string]string{"name": "Ada"}) }},
		{"protobuf", "application/x-protobuf", func(c *Context) error { return c.Protobuf(201, wrapperspb.String("Ada")) }},
		{"msgpack", "application/msgpack", func(c *Context) error { return c.MsgPack(201, map[string]string{"name": "Ada"}) }},
		{"bson", "application/bson", func(c *Context) error { return c.BSON(201, map[string]string{"name": "Ada"}) }},
		{"data", "application/octet-stream", func(c *Context) error { return c.Data(201, "application/octet-stream", []byte{1}) }},
		{"pdf", "application/pdf", func(c *Context) error { return c.PDF(201, []byte("%PDF")) }},
		{"reader", "text/custom", func(c *Context) error { return c.DataFromReader(201, 3, "text/custom", strings.NewReader("Ada"), nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testSite(t)
			s.API("/api", func(r *Router) { r.Get("/format", tc.handler) })
			w := request(prepare(t, s), "GET", "/api/format", "", "", nil)
			require.Equal(t, 201, w.Code, w.Body.String())
			require.Equal(t, tc.kind, w.Header().Get("Content-Type"))
			require.NotEmpty(t, w.Body.Bytes())
		})
	}
}
