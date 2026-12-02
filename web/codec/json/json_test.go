package json_test

import (
	"bytes"
	stdjson "encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"
	"github.com/go-hypercube/go-hypercube/web/codec/json/gojson"
	"github.com/go-hypercube/go-hypercube/web/codec/json/sonic"
	"github.com/stretchr/testify/require"
)

// errIO identifies injected reader, writer, and custom-marshaler failures.
var errIO = errors.New("test I/O failure")

// customValue exercises the json.Marshaler contract across backends.
type customValue struct{}

// MarshalJSON emits a fixed object to verify custom encoding is respected.
func (customValue) MarshalJSON() ([]byte, error) { return []byte(`{"custom":true}`), nil }

// failingValue injects a distinguishable encoding error.
type failingValue struct{}

// MarshalJSON reports errIO without returning any JSON.
func (failingValue) MarshalJSON() ([]byte, error) { return nil, errIO }

// brokenReader tests whether decoders preserve input failures.
type brokenReader struct {
	// err is returned by every read.
	err error
}

// Read returns the configured input failure.
func (r brokenReader) Read([]byte) (int, error) { return 0, r.err }

// brokenWriter tests whether encoders preserve output failures.
type brokenWriter struct{}

// Write rejects every output attempt with errIO.
func (brokenWriter) Write([]byte) (int, error) { return 0, errIO }

// TestCodecContract verifies shared encoding, decoding, I/O, and concurrency semantics.
func TestCodecContract(t *testing.T) {
	for _, backend := range []struct {
		name string
		new  func(*testing.T) jsoncodec.Codec
	}{
		{"stdlib", func(*testing.T) jsoncodec.Codec { return jsoncodec.Stdlib{} }},
		{"gojson", func(*testing.T) jsoncodec.Codec { return gojson.New() }},
		{"sonic", func(t *testing.T) jsoncodec.Codec {
			t.Helper()
			codec, err := sonic.New()
			if errors.Is(err, sonic.ErrUnsupported) {
				t.Skip("Sonic is unsupported on this target")
			}
			require.NoError(t, err)
			return codec
		}},
	} {
		t.Run(backend.name, func(t *testing.T) {
			codec := backend.new(t)
			t.Run("values", func(t *testing.T) {
				for _, value := range []any{
					nil, true, 42, "<Ada>& مرحبا 😀",
					[]int{},
					[]int(nil),
					map[string]any{"z": 1, "a": []any{true, nil, "é"}},
					struct {
						Name   string `json:"name"`
						Hidden string `json:"-"`
						Empty  string `json:"empty,omitempty"`
					}{Name: "Ada", Hidden: "secret"},
					customValue{},
				} {
					want, err := stdjson.Marshal(value)
					require.NoError(t, err)
					got, err := codec.Marshal(value)
					require.NoError(t, err)
					require.Equal(t, string(want), string(got))
					var decoded any
					require.NoError(t, codec.Unmarshal(got, &decoded))
					var standard any
					require.NoError(t, stdjson.Unmarshal(want, &standard))
					require.Equal(t, standard, decoded)
				}
			})
			t.Run("indent and encoder options", func(t *testing.T) {
				value := map[string]string{"name": "<Ada>&"}
				want, err := stdjson.MarshalIndent(value, "prefix", "  ")
				require.NoError(t, err)
				got, err := codec.MarshalIndent(value, "prefix", "  ")
				require.NoError(t, err)
				require.Equal(t, string(want), string(got))
				var buf bytes.Buffer
				encoder := codec.NewEncoder(&buf)
				encoder.SetEscapeHTML(false)
				require.NoError(t, encoder.Encode(value))
				require.Equal(t, "{\"name\":\"<Ada>&\"}\n", buf.String())
			})
			t.Run("decoder options and stream", func(t *testing.T) {
				decoder := codec.NewDecoder(strings.NewReader("{\"n\":9007199254740993}\ntrue \n"))
				decoder.UseNumber()
				var value map[string]any
				require.NoError(t, decoder.Decode(&value))
				require.Equal(t, stdjson.Number("9007199254740993"), value["n"])
				var next bool
				require.NoError(t, decoder.Decode(&next))
				require.True(t, next)
				require.ErrorIs(t, decoder.Decode(&next), io.EOF)
				decoder = codec.NewDecoder(strings.NewReader(`{"unknown":true}`))
				decoder.DisallowUnknownFields()
				require.Error(t, decoder.Decode(&struct{}{}))
			})
			t.Run("invalid values", func(t *testing.T) {
				for _, value := range []any{make(chan int), math.NaN(), math.Inf(1)} {
					_, err := codec.Marshal(value)
					require.Error(t, err)
				}
				_, err := codec.Marshal(failingValue{})
				require.ErrorIs(t, err, errIO)
				for _, input := range []string{"", "{", "{} {}", `{"x":}`, `"unterminated`} {
					var dst any
					require.Error(t, codec.Unmarshal([]byte(input), &dst), input)
				}
			})
			t.Run("I/O errors", func(t *testing.T) {
				var dst any
				require.ErrorIs(t, codec.NewDecoder(brokenReader{errIO}).Decode(&dst), errIO)
				limit := &http.MaxBytesError{Limit: 1}
				var got *http.MaxBytesError
				require.ErrorAs(t, codec.NewDecoder(brokenReader{limit}).Decode(&dst), &got)
				require.Equal(t, limit, got)
				require.ErrorIs(t, codec.NewEncoder(brokenWriter{}).Encode(map[string]int{"n": 1}), errIO)
			})
			for range 8 {
				t.Run("concurrent", func(t *testing.T) {
					t.Parallel()
					data, err := codec.Marshal(map[string]int{"value": 42})
					require.NoError(t, err)
					var dst struct {
						Value int `json:"value"`
					}
					require.NoError(t, codec.Unmarshal(data, &dst))
					require.Equal(t, 42, dst.Value)
				})
			}
		})
	}
}
