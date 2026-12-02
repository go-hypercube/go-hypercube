package render_test

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"html/template"
	"io"
	"net/http"
	"strings"
	"testing"

	jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"
	"github.com/go-hypercube/go-hypercube/web/render"
	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/require"
	"github.com/ugorji/go/codec"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// errOutput identifies injected encoding and I/O failures.
var errOutput = errors.New("output failed")

// failedWriter rejects rendered payloads with a sentinel error.
type failedWriter struct{}

// Write reports errOutput without accepting bytes.
func (failedWriter) Write([]byte) (int, error) { return 0, errOutput }

// shortWriter violates io.Writer to verify short writes are detected.
type shortWriter struct{}

// Write accepts only half of the payload without reporting an error.
func (shortWriter) Write(b []byte) (int, error) { return len(b) / 2, nil }

// failedReader injects a streaming input failure.
type failedReader struct{}

// Read fails before supplying any payload bytes.
func (failedReader) Read([]byte) (int, error) { return 0, errOutput }

// badJSON exercises buffered JSON encoding failures.
type badJSON struct{}

// MarshalJSON returns a sentinel error before output is available.
func (badJSON) MarshalJSON() ([]byte, error) { return nil, errOutput }

// badYAML exercises buffered YAML encoding failures.
type badYAML struct{}

// MarshalYAML returns a sentinel error before output is available.
func (badYAML) MarshalYAML() (any, error) { return nil, errOutput }

// badBinary exercises MessagePack custom-marshaler failures.
type badBinary struct{}

// MarshalBinary rejects binary encoding with a sentinel error.
func (badBinary) MarshalBinary() ([]byte, error) { return nil, errOutput }

// UnmarshalBinary completes the codec library's paired marshaler contract.
func (*badBinary) UnmarshalBinary([]byte) error { return nil }

// TestJSONRepresentations checks JSON variants, escaping, callbacks, and output errors.
func TestJSONRepresentations(t *testing.T) {
	codec := jsoncodec.Stdlib{}
	for _, tc := range []struct {
		name        string
		r           render.Renderer
		body        string
		contentType string
	}{
		{"json", render.JSON{Data: map[string]string{"name": "<Ada>"}, Codec: codec}, "{\"name\":\"\\u003cAda\\u003e\"}\n", "application/json; charset=utf-8"},
		{"indent", render.IndentedJSON{Data: map[string]int{"n": 1}, Codec: codec}, "{\n    \"n\": 1\n}\n", "application/json; charset=utf-8"},
		{"pure", render.PureJSON{Data: "<Ada>&", Codec: codec}, "\"<Ada>&\"\n", "application/json; charset=utf-8"},
		{"ascii", render.ASCIIJSON{Data: "é😀", Codec: codec}, "\"\\u00e9\\ud83d\\ude00\"\n", "application/json; charset=utf-8"},
		{"jsonp", render.JSONP{Data: 42, Codec: codec, Callback: "app.$done"}, "app.$done(42);\n", "application/javascript; charset=utf-8"},
		{"jsonp-empty", render.JSONP{Data: 42, Codec: codec}, "42\n", "application/json; charset=utf-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			headers := http.Header{}
			tc.r.WriteHeaders(headers)
			require.Equal(t, tc.contentType, headers.Get("Content-Type"))
			require.NoError(t, tc.r.Render(&buf))
			require.Equal(t, tc.body, buf.String())
			require.ErrorIs(t, tc.r.Render(failedWriter{}), errOutput)
		})
	}
	var decoded string
	var ascii bytes.Buffer
	require.NoError(t, (render.ASCIIJSON{Data: "مرحباé😀", Codec: codec}).Render(&ascii))
	require.NoError(t, json.Unmarshal(ascii.Bytes(), &decoded))
	require.Equal(t, "مرحباé😀", decoded)
	for _, callback := range []string{"alert(1)", "x);evil()//", "a[0]", "a..b", "a\n", "a;", "é"} {
		var buf bytes.Buffer
		err := (render.JSONP{Data: 42, Codec: codec, Callback: callback}).Render(&buf)
		require.ErrorIs(t, err, render.ErrInvalidCallback, callback)
		require.Empty(t, buf.String())
	}
}

// TestFiniteRenderers checks media types, payloads, and writer errors for each format.
func TestFiniteRenderers(t *testing.T) {
	for _, tc := range []struct {
		name        string
		r           render.Renderer
		contentType string
		check       func(*testing.T, []byte)
	}{
		{"text", render.Text{Body: "Ada"}, "text/plain; charset=utf-8", func(t *testing.T, b []byte) {
			t.Helper()
			require.Equal(t, "Ada", string(b))
		}},
		{"html", render.HTML{Body: "<b>Ada</b>"}, "text/html; charset=utf-8", func(t *testing.T, b []byte) {
			t.Helper()
			require.Equal(t, "<b>Ada</b>", string(b))
		}},
		{"template", render.Template{Template: template.Must(template.New("view").Parse("<b>{{.}}</b>")), Name: "view", Data: "<Ada>"}, "text/html; charset=utf-8", func(t *testing.T, b []byte) {
			t.Helper()
			require.Equal(t, "<b>&lt;Ada&gt;</b>", string(b))
		}},
		{"xml", render.XML{Data: struct {
			XMLName xml.Name `xml:"person"`
			Name    string   `xml:"name"`
		}{Name: "Ada"}}, "application/xml; charset=utf-8", func(t *testing.T, b []byte) {
			t.Helper()
			require.Equal(t, "<person><name>Ada</name></person>", string(b))
		}},
		{"yaml", render.YAML{Data: map[string]string{"name": "Ada"}}, "application/yaml; charset=utf-8", func(t *testing.T, b []byte) {
			t.Helper()

			var dst map[string]string
			require.NoError(t, yaml.Unmarshal(b, &dst))
			require.Equal(t, map[string]string{"name": "Ada"}, dst)
		}},
		{"toml", render.TOML{Data: map[string]string{"name": "Ada"}}, "application/toml; charset=utf-8", func(t *testing.T, b []byte) {
			t.Helper()

			var dst map[string]string
			require.NoError(t, toml.Unmarshal(b, &dst))
			require.Equal(t, map[string]string{"name": "Ada"}, dst)
		}},
		{"protobuf", render.Protobuf{Data: wrapperspb.String("Ada")}, "application/x-protobuf", func(t *testing.T, b []byte) {
			t.Helper()

			dst := &wrapperspb.StringValue{}
			require.NoError(t, proto.Unmarshal(b, dst))
			require.Equal(t, "Ada", dst.Value)
		}},
		{"msgpack", render.MsgPack{Data: map[string]string{"name": "Ada"}}, "application/msgpack", func(t *testing.T, b []byte) {
			t.Helper()

			var dst map[string]string
			var handle codec.MsgpackHandle
			require.NoError(t, codec.NewDecoderBytes(b, &handle).Decode(&dst))
			require.Equal(t, map[string]string{"name": "Ada"}, dst)
		}},
		{"bson", render.BSON{Data: map[string]string{"name": "Ada"}}, "application/bson", func(t *testing.T, b []byte) {
			t.Helper()

			var dst map[string]string
			require.NoError(t, bson.Unmarshal(b, &dst))
			require.Equal(t, map[string]string{"name": "Ada"}, dst)
		}},
		{"data", render.Data{ContentType: "application/octet-stream", Data: []byte{0, 1, 2}}, "application/octet-stream", func(t *testing.T, b []byte) {
			t.Helper()
			require.Equal(t, []byte{0, 1, 2}, b)
		}},
		{"pdf", render.PDF{Data: []byte("%PDF-1.7")}, "application/pdf", func(t *testing.T, b []byte) {
			t.Helper()
			require.Equal(t, "%PDF-1.7", string(b))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			headers := http.Header{}
			tc.r.WriteHeaders(headers)
			require.Equal(t, tc.contentType, headers.Get("Content-Type"))
			require.NoError(t, tc.r.Render(&buf))
			tc.check(t, buf.Bytes())
			require.ErrorIs(t, tc.r.Render(failedWriter{}), errOutput)
			require.ErrorIs(t, tc.r.Render(shortWriter{}), io.ErrShortWrite)
			headers.Set("Content-Type", "custom/type")
			tc.r.WriteHeaders(headers)
			require.Equal(t, "custom/type", headers.Get("Content-Type"))
		})
	}
}

// TestEncodingFailuresDoNotWrite verifies failed finite encodings never emit prefixes.
func TestEncodingFailuresDoNotWrite(t *testing.T) {
	codec := jsoncodec.Stdlib{}
	for _, r := range []render.Renderer{
		render.JSON{Data: badJSON{}, Codec: codec},
		render.IndentedJSON{Data: badJSON{}, Codec: codec},
		render.PureJSON{Data: badJSON{}, Codec: codec},
		render.ASCIIJSON{Data: badJSON{}, Codec: codec},
		render.JSONP{Data: badJSON{}, Codec: codec, Callback: "done"},
		render.JSON{},
		render.IndentedJSON{},
		render.PureJSON{},
		render.ASCIIJSON{},
		render.JSONP{Callback: "done"},
		render.Template{},
		render.Template{Template: template.Must(template.New("bad").Parse("prefix{{.Missing}}")), Name: "bad", Data: struct{}{}},
		render.XML{Data: make(chan int)},
		render.YAML{Data: badYAML{}},
		render.TOML{Data: map[string]any{"bad": func() {}}},
		render.MsgPack{Data: badBinary{}},
		render.BSON{Data: make(chan int)},
		render.Protobuf{Data: &descriptorpb.UninterpretedOption_NamePart{}},
	} {
		var buf bytes.Buffer
		require.Error(t, r.Render(&buf), "%T", r)
		require.Empty(t, buf.String(), "%T", r)
	}
}

// TestReaderMetadataAndFailures checks header ownership, lengths, and streaming errors.
func TestReaderMetadataAndFailures(t *testing.T) {
	extra := map[string]string{"X-Document": "yes"}
	r := render.Reader{ContentType: "text/custom", ContentLength: 3, Reader: strings.NewReader("Ada"), Headers: extra}
	h := http.Header{}
	r.WriteHeaders(h)
	require.Equal(t, "3", h.Get("Content-Length"))
	require.Equal(t, "text/custom", h.Get("Content-Type"))
	require.Equal(t, "yes", h.Get("X-Document"))
	require.Equal(t, map[string]string{"X-Document": "yes"}, extra)
	var buf bytes.Buffer
	require.NoError(t, r.Render(&buf))
	require.Equal(t, "Ada", buf.String())
	h = http.Header{}
	(render.Reader{ContentLength: -1}).WriteHeaders(h)
	require.Empty(t, h.Get("Content-Length"))
	require.ErrorIs(t, (render.Reader{Reader: failedReader{}}).Render(&buf), errOutput)
	require.ErrorIs(t, (render.Reader{Reader: strings.NewReader("Ada")}).Render(failedWriter{}), errOutput)
	require.ErrorIs(t, (render.Reader{Reader: strings.NewReader("Ada")}).Render(shortWriter{}), io.ErrShortWrite)
	require.Error(t, (render.Reader{}).Render(&buf))
	require.Error(t, (render.Reader{Reader: (*strings.Reader)(nil)}).Render(&buf))
}
