package pagination

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// testPosition models a non-null rank and unique ID tuple.
type testPosition struct {
	// Rank is the primary sort key.
	Rank int64 `json:"rank"`
	// ID breaks ties within a rank.
	ID int64 `json:"id"`
}

// comparePosition orders tuples by rank then unique ID.
func comparePosition(a, b testPosition) int {
	if n := cmp.Compare(a.Rank, b.Rank); n != 0 {
		return n
	}
	return cmp.Compare(a.ID, b.ID)
}

// positionOptions supplies a deterministic in-memory adapter for tests.
func positionOptions(rows []testPosition) Options[testPosition, testPosition] {
	return Options[testPosition, testPosition]{
		Scope:    "users:tenant-7:rank-id:v1",
		Position: func(v testPosition) testPosition { return v },
		Compare:  comparePosition,
		ValidatePosition: func(v testPosition) error {
			if v.ID <= 0 {
				return errors.New("invalid id")
			}
			return nil
		},
		Fetch: func(_ context.Context, after *testPosition, limit int) ([]testPosition, error) {
			out := make([]testPosition, 0)
			for _, row := range rows {
				if after == nil || comparePosition(row, *after) > 0 {
					out = append(out, row)
					if len(out) == limit {
						break
					}
				}
			}
			return out, nil
		},
	}
}

// TestPageLookahead pins tuple tie handling and the last returned cursor position.
func TestPageLookahead(t *testing.T) {
	rows := []testPosition{{1, 1}, {1, 2}, {1, 3}, {2, 4}, {2, 5}}
	opts := positionOptions(rows)
	fetch := opts.Fetch
	var boundaries []*testPosition
	opts.Fetch = func(ctx context.Context, after *testPosition, limit int) ([]testPosition, error) {
		require.Equal(t, t.Context(), ctx)
		require.Equal(t, 3, limit)
		boundaries = append(boundaries, after)
		return fetch(ctx, after, limit)
	}
	p, err := New(opts)
	require.NoError(t, err)
	a, err := p.Page(t.Context(), Request{Limit: 2})
	require.NoError(t, err)
	require.Equal(t, rows[:2], a.Items)
	require.True(t, a.HasMore)
	require.NotEmpty(t, a.NextCursor)
	b, err := p.Page(t.Context(), Request{Limit: 2, After: a.NextCursor})
	require.NoError(t, err)
	require.Equal(t, rows[2:4], b.Items)
	require.True(t, b.HasMore)
	c, err := p.Page(t.Context(), Request{Limit: 2, After: b.NextCursor})
	require.NoError(t, err)
	require.Equal(t, rows[4:], c.Items)
	require.False(t, c.HasMore)
	require.Empty(t, c.NextCursor)
	require.Nil(t, boundaries[0])
	require.Equal(t, rows[1], *boundaries[1])
	require.Equal(t, rows[3], *boundaries[2])
	for _, input := range [][]testPosition{nil, {}, rows[:2]} {
		p, err := New(positionOptions(input))
		require.NoError(t, err)
		page, err := p.Page(t.Context(), Request{Limit: 2})
		require.NoError(t, err)
		require.NotNil(t, page.Items)
		require.Len(t, page.Items, len(input))
		require.False(t, page.HasMore)
		require.Empty(t, page.NextCursor)
	}
}

// TestPageLimits verifies bounds are enforced before the fetch and defaults reach the adapter.
func TestPageLimits(t *testing.T) {
	for _, tc := range []struct{ limit, fetchLimit int }{{0, 21}, {1, 2}, {100, 101}, {-1, 0}, {101, 0}} {
		t.Run(strconv.Itoa(tc.limit), func(t *testing.T) {
			opts := positionOptions(nil)
			called := false
			opts.Fetch = func(_ context.Context, _ *testPosition, limit int) ([]testPosition, error) {
				called = true
				require.Equal(t, tc.fetchLimit, limit)
				return nil, nil
			}
			p, err := New(opts)
			require.NoError(t, err)
			_, err = p.Page(t.Context(), Request{Limit: tc.limit})
			if tc.fetchLimit == 0 {
				require.ErrorIs(t, err, ErrInvalidLimit)
				require.False(t, called)
			} else {
				require.NoError(t, err)
				require.True(t, called)
			}
		})
	}
}

// TestInvalidOptions requires explicit query, ordering, extraction, and validation policy.
func TestInvalidOptions(t *testing.T) {
	for _, change := range []func(*Options[testPosition, testPosition]){
		func(o *Options[testPosition, testPosition]) { o.Scope = " " },
		func(o *Options[testPosition, testPosition]) { o.Fetch = nil },
		func(o *Options[testPosition, testPosition]) { o.Position = nil },
		func(o *Options[testPosition, testPosition]) { o.Compare = nil },
		func(o *Options[testPosition, testPosition]) { o.ValidatePosition = nil },
	} {
		opts := positionOptions(nil)
		change(&opts)
		_, err := New(opts)
		require.ErrorIs(t, err, ErrInvalidOptions)
	}
}

// TestPageInvalidResult prevents broken adapters from emitting unusable cursors.
func TestPageInvalidResult(t *testing.T) {
	for name, rows := range map[string][]testPosition{
		"duplicate": {{1, 1}, {1, 1}}, "reversed": {{1, 2}, {1, 1}}, "too-many": {{1, 1}, {1, 2}, {1, 3}}, "invalid": {{1, 0}}, "invalid-lookahead": {{1, 1}, {2, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			opts := positionOptions(nil)
			opts.Fetch = func(context.Context, *testPosition, int) ([]testPosition, error) { return rows, nil }
			p, err := New(opts)
			require.NoError(t, err)
			page, err := p.Page(t.Context(), Request{Limit: 1})
			require.ErrorIs(t, err, ErrInvalidResult)
			require.Equal(t, Page[testPosition]{}, page)
		})
	}
	opts := positionOptions([]testPosition{{1, 1}, {1, 2}})
	p, err := New(opts)
	require.NoError(t, err)
	first, err := p.Page(t.Context(), Request{Limit: 1})
	require.NoError(t, err)
	opts.Fetch = func(context.Context, *testPosition, int) ([]testPosition, error) { return []testPosition{{1, 1}}, nil }
	p, err = New(opts)
	require.NoError(t, err)
	_, err = p.Page(t.Context(), Request{Limit: 1, After: first.NextCursor})
	require.ErrorIs(t, err, ErrInvalidResult)
}

// TestPageDescending uses traversal order rather than natural ascending values.
func TestPageDescending(t *testing.T) {
	opts := positionOptions(nil)
	opts.Compare = func(a, b testPosition) int { return -comparePosition(a, b) }
	opts.Fetch = func(_ context.Context, after *testPosition, limit int) ([]testPosition, error) {
		rows := []testPosition{{2, 3}, {1, 2}, {1, 1}}
		out := []testPosition{}
		for _, v := range rows {
			if after == nil || opts.Compare(v, *after) > 0 {
				out = append(out, v)
				if len(out) == limit {
					break
				}
			}
		}
		return out, nil
	}
	p, err := New(opts)
	require.NoError(t, err)
	a, err := p.Page(t.Context(), Request{Limit: 2})
	require.NoError(t, err)
	require.Equal(t, []testPosition{{2, 3}, {1, 2}}, a.Items)
	b, err := p.Page(t.Context(), Request{Limit: 2, After: a.NextCursor})
	require.NoError(t, err)
	require.Equal(t, []testPosition{{1, 1}}, b.Items)
}

// TestPageErrors preserves fetch errors and refuses success after context cancellation.
func TestPageErrors(t *testing.T) {
	failure := errors.New("fetch")
	for _, cancelBefore := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		opts := positionOptions(nil)
		calls := 0
		opts.Fetch = func(context.Context, *testPosition, int) ([]testPosition, error) {
			calls++
			if !cancelBefore {
				cancel()
				return nil, nil
			}
			return nil, failure
		}
		if cancelBefore {
			cancel()
		}
		p, err := New(opts)
		require.NoError(t, err)
		page, err := p.Page(ctx, Request{})
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, Page[testPosition]{}, page)
		if cancelBefore {
			require.Zero(t, calls)
		} else {
			require.Equal(t, 1, calls)
		}
		cancel()
	}
	opts := positionOptions(nil)
	opts.Fetch = func(context.Context, *testPosition, int) ([]testPosition, error) { return nil, failure }
	p, err := New(opts)
	require.NoError(t, err)
	page, err := p.Page(t.Context(), Request{})
	require.ErrorIs(t, err, failure)
	require.Equal(t, Page[testPosition]{}, page)
}
