package pagination

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// cursorToken builds literal envelope fixtures independent of the production encoder.
func cursorToken(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// TestCursorValidation rejects invalid client input before accessing data.
func TestCursorValidation(t *testing.T) {
	for name, token := range map[string]string{
		"base64": "!", "huge": strings.Repeat("A", 4097), "json": cursorToken("{"), "trailing": cursorToken(`{"version":1,"scope":"users:tenant-7:rank-id:v1","position":{"rank":1,"id":2}} {}`),
		"version": cursorToken(`{"version":2,"scope":"users:tenant-7:rank-id:v1","position":{"rank":1,"id":2}}`),
		"missing": cursorToken(`{"version":1,"scope":"users:tenant-7:rank-id:v1"}`),
		"null":    cursorToken(`{"version":1,"scope":"users:tenant-7:rank-id:v1","position":null}`),
		"invalid": cursorToken(`{"version":1,"scope":"users:tenant-7:rank-id:v1","position":{"rank":1,"id":0}}`),
		"unknown": cursorToken(`{"version":1,"scope":"users:tenant-7:rank-id:v1","position":{"rank":1,"id":2},"extra":true}`),
		"type":    cursorToken(`{"version":1,"scope":"users:tenant-7:rank-id:v1","position":{"rank":1,"id":"two"}}`),
	} {
		t.Run(name, func(t *testing.T) {
			opts := positionOptions(nil)
			opts.Fetch = func(context.Context, *testPosition, int) ([]testPosition, error) {
				t.Fatal("fetch called")
				return nil, nil
			}
			p, err := New(opts)
			require.NoError(t, err)
			_, err = p.Page(t.Context(), Request{After: token})
			require.ErrorIs(t, err, ErrInvalidCursor)
			require.NotContains(t, err.Error(), token)
		})
	}
}

// TestCursorLargeInteger preserves integer precision across JSON cursor round trips.
func TestCursorLargeInteger(t *testing.T) {
	opts := positionOptions([]testPosition{{1, 9007199254740993}, {1, 9007199254740994}})
	p, err := New(opts)
	require.NoError(t, err)
	a, err := p.Page(t.Context(), Request{Limit: 1})
	require.NoError(t, err)
	b, err := p.Page(t.Context(), Request{Limit: 1, After: a.NextCursor})
	require.NoError(t, err)
	require.Equal(t, int64(9007199254740994), b.Items[0].ID)
}

// TestCursorScope prevents reuse between query identities.
func TestCursorScope(t *testing.T) {
	opts := positionOptions([]testPosition{{1, 1}, {1, 2}})
	p, err := New(opts)
	require.NoError(t, err)
	a, err := p.Page(t.Context(), Request{Limit: 1})
	require.NoError(t, err)
	opts.Scope = "users:tenant-8:rank-id:v1"
	opts.Fetch = func(context.Context, *testPosition, int) ([]testPosition, error) {
		t.Fatal("fetch called")
		return nil, nil
	}
	p, err = New(opts)
	require.NoError(t, err)
	_, err = p.Page(t.Context(), Request{After: a.NextCursor})
	require.ErrorIs(t, err, ErrInvalidCursor)
}

// TestCursorInvalidOutput rejects unencodable or overlarge generated positions.
func TestCursorInvalidOutput(t *testing.T) {
	for _, value := range []any{strings.Repeat("x", 4097), make(chan int)} {
		opts := Options[int, any]{Scope: "output", Fetch: func(context.Context, *any, int) ([]int, error) { return []int{1, 2}, nil }, Position: func(i int) any {
			if i == 1 {
				return value
			}
			return "z"
		}, Compare: func(any, any) int { return -1 }, ValidatePosition: func(any) error { return nil }}
		p, err := New(opts)
		require.NoError(t, err)
		_, err = p.Page(t.Context(), Request{Limit: 1})
		require.ErrorIs(t, err, ErrInvalidResult)
	}
}

// FuzzCursorDecoder checks bounded untrusted tokens never panic or reach Fetch invalidly.
func FuzzCursorDecoder(f *testing.F) {
	f.Add("!")
	f.Add(cursorToken(`{"version":1,"scope":"users:tenant-7:rank-id:v1","position":{"rank":1,"id":2}}`))
	f.Fuzz(func(t *testing.T, token string) {
		if token == "" {
			return
		}
		opts := positionOptions(nil)
		called := false
		opts.Fetch = func(_ context.Context, after *testPosition, _ int) ([]testPosition, error) {
			called = true
			require.NotNil(t, after)
			require.Positive(t, after.ID)
			return nil, nil
		}
		p, err := New(opts)
		require.NoError(t, err)
		_, err = p.Page(t.Context(), Request{After: token})
		if err != nil {
			require.ErrorIs(t, err, ErrInvalidCursor)
			require.False(t, called)
		} else {
			require.True(t, called)
			require.LessOrEqual(t, len(token), 4096)
			data, err := base64.RawURLEncoding.DecodeString(token)
			require.NoError(t, err)
			var envelope struct {
				Version  int
				Scope    string
				Position *testPosition
			}
			require.NoError(t, json.Unmarshal(data, &envelope))
			require.Equal(t, 1, envelope.Version)
			require.Equal(t, opts.Scope, envelope.Scope)
		}
	})
}
