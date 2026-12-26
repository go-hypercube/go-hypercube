package payload

import (
	"bytes"
	"context"
	"encoding/hex"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// fixture uses fixed keys exclusively for tests.
func fixture(t *testing.T) (*Protector, Metadata) {
	t.Helper()
	p, err := New(Options{ActiveKeyID: "test", Keys: map[string][]byte{"test": bytes.Repeat([]byte{7}, 32)}})
	require.NoError(t, err)
	return p, Metadata{"id", "queue", "ns", "job"}
}

func TestRoundTripsAndOwnership(t *testing.T) {
	p, m := fixture(t)
	for _, input := range [][]byte{nil, {}, {0, 255, 1}, []byte("HCJP\x00")} {
		sealed, err := p.Seal(t.Context(), m, input)
		require.NoError(t, err)
		retained := bytes.Clone(sealed)
		opened, err := p.Open(t.Context(), m, sealed)
		require.NoError(t, err)
		require.Equal(t, input, opened)
		if len(opened) > 0 {
			opened[0] ^= 255
		}
		require.Equal(t, retained, sealed)
	}
	key := bytes.Repeat([]byte{7}, 32)
	keys := map[string][]byte{"test": key}
	copied, err := New(Options{ActiveKeyID: "test", Keys: keys})
	require.NoError(t, err)
	key[0] = 8
	delete(keys, "test")
	sealed, err := p.Seal(t.Context(), m, []byte("secret"))
	require.NoError(t, err)
	opened, err := copied.Open(t.Context(), m, sealed)
	require.NoError(t, err)
	require.Equal(t, []byte("secret"), opened)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for range 10 {
				b, e := p.Seal(t.Context(), m, nil)
				if e != nil {
					t.Error(e)
					return
				}
				if _, e = p.Open(t.Context(), m, b); e != nil {
					t.Error(e)
				}
			}
		})
	}
	wg.Wait()
}

func TestParsingAndAuthentication(t *testing.T) {
	p, m := fixture(t)
	b, err := p.Seal(t.Context(), m, []byte("secret"))
	require.NoError(t, err)
	for n := 0; n < len(b); n++ {
		out, e := p.Open(t.Context(), m, b[:n])
		require.Error(t, e)
		require.Nil(t, out)
	}
	for n := range b {
		bad := bytes.Clone(b)
		bad[n] ^= 128
		out, e := p.Open(t.Context(), m, bad)
		require.Error(t, e)
		require.Nil(t, out)
	}
	out, err := p.Open(t.Context(), m, append(bytes.Clone(b), 0))
	require.ErrorIs(t, err, ErrAuthentication)
	require.Nil(t, out)
	for _, changed := range []Metadata{{"other", m.QueueName, m.Namespace, m.JobName}, {m.MessageID, "other", m.Namespace, m.JobName}, {m.MessageID, m.QueueName, "other", m.JobName}, {m.MessageID, m.QueueName, m.Namespace, "other"}} {
		out, err = p.Open(t.Context(), changed, b)
		require.ErrorIs(t, err, ErrAuthentication)
		require.Nil(t, out)
	}
	for _, n := range []int{4, 5} {
		bad := bytes.Clone(b)
		bad[n] = 2
		_, err = p.Open(t.Context(), m, bad)
		require.ErrorIs(t, err, ErrUnsupportedEnvelope)
	}
	disabled, err := New(Options{})
	require.NoError(t, err)
	_, err = disabled.Seal(t.Context(), m, nil)
	require.ErrorIs(t, err, ErrUnavailable)
	_, err = disabled.Open(t.Context(), m, b)
	require.ErrorIs(t, err, ErrUnknownKey)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = p.Open(ctx, m, b)
	require.ErrorIs(t, err, context.Canceled)
	header := b[:11]
	for _, inner := range [][]byte{{2}, {0, 1}, {}} {
		body := aead(p.options.Keys["test"]).Seal(nil, nil, inner, aad(header, m))
		_, err = p.Open(t.Context(), m, append(bytes.Clone(header), body...))
		require.ErrorIs(t, err, ErrInvalidEnvelope)
	}
}

func TestInvalidOptionsAndDuplicateJSON(t *testing.T) {
	for _, op := range []Options{{RequireAll: true}, {Keys: map[string][]byte{}}, {ActiveKeyID: "missing"}, {ActiveKeyID: "bad!", Keys: map[string][]byte{"bad!": make([]byte, 32)}}, {ActiveKeyID: "a", Keys: map[string][]byte{"a": make([]byte, 31)}}} {
		_, err := New(op)
		require.ErrorIs(t, err, ErrInvalidOptions)
	}
	for _, raw := range []string{`null`, `[]`, `{}`, `{"a":"AA==","a":"AA=="}`, `{"a":1}`, `{"a":"!"}`, `{} {}`} {
		keys, err := parseKeys(raw)
		if err == nil {
			_, err = New(Options{ActiveKeyID: "a", Keys: keys})
		}
		require.Error(t, err)
	}
}

func FuzzOpen(f *testing.F) {
	f.Add([]byte("HCJP\x01\x01\x01a"))
	p, _ := New(Options{ActiveKeyID: "test", Keys: map[string][]byte{"test": make([]byte, 32)}})
	f.Fuzz(func(t *testing.T, b []byte) {
		out, err := p.Open(t.Context(), Metadata{"id", "q", "", "j"}, b)
		if err != nil && out != nil {
			t.Fatal("plaintext on failure")
		}
	})
}

func TestRotationAndKeyRestoration(t *testing.T) {
	old, m := fixture(t)
	previous, err := old.Seal(t.Context(), m, []byte("retained"))
	require.NoError(t, err)
	ring := map[string][]byte{"test": bytes.Repeat([]byte{7}, 32), "new": bytes.Repeat([]byte{9}, 32)}
	rotated, err := New(Options{ActiveKeyID: "new", Keys: ring})
	require.NoError(t, err)
	current, err := rotated.Seal(t.Context(), m, []byte("new"))
	require.NoError(t, err)
	require.Equal(t, "new", string(current[7:10]))
	opened, err := rotated.Open(t.Context(), m, previous)
	require.NoError(t, err)
	require.Equal(t, []byte("retained"), opened)
	delete(ring, "test")
	removed, err := New(Options{ActiveKeyID: "new", Keys: ring})
	require.NoError(t, err)
	_, err = removed.Open(t.Context(), m, previous)
	require.ErrorIs(t, err, ErrUnknownKey)
	ring["test"] = bytes.Repeat([]byte{8}, 32)
	wrong, err := New(Options{ActiveKeyID: "new", Keys: ring})
	require.NoError(t, err)
	_, err = wrong.Open(t.Context(), m, previous)
	require.ErrorIs(t, err, ErrAuthentication)
	ring["test"] = bytes.Repeat([]byte{7}, 32)
	restored, err := New(Options{ActiveKeyID: "new", Keys: ring})
	require.NoError(t, err)
	opened, err = restored.Open(t.Context(), m, previous)
	require.NoError(t, err)
	require.Equal(t, []byte("retained"), opened)
}

// TestVersionOneFixture checks interoperability with a fixed standard GCM nonce
// and wire fixture, independently generated using cipher.NewGCM.
func TestVersionOneFixture(t *testing.T) {
	p, m := fixture(t)
	envelope, err := hex.DecodeString("48434a5001010474657374000102030405060708090a0b19e78008697cab2c17426af4df5643ae975a39a42bdc0e73")
	require.NoError(t, err)
	opened, err := p.Open(t.Context(), m, envelope)
	require.NoError(t, err)
	require.Equal(t, []byte("fixture"), opened)
}
