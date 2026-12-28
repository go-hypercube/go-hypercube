package resource

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/go-hypercube/go-hypercube/pagination"
	"github.com/stretchr/testify/require"
)

// sourceUser includes exported fields that must not appear in a response.
type sourceUser struct {
	// ID identifies the user.
	ID int
	// Name is public display text.
	Name string
	// PasswordHash is private credential data.
	PasswordHash string
	// Token is private authentication data.
	Token string
}

// publicUser is the complete response allowlist.
type publicUser struct {
	// ID identifies the user.
	ID int `json:"id"`
	// Name is the public display text.
	Name string `json:"name"`
}

// projectUser explicitly selects public fields without serializing sourceUser.
func projectUser(_ context.Context, user sourceUser) (publicUser, error) {
	return publicUser{user.ID, user.Name}, nil
}

// userFixture supplies a source with identifiable private markers.
func userFixture() sourceUser { return sourceUser{1, "Ada", "PRIVATE_HASH", "PRIVATE_TOKEN"} }

// assertJSON checks exact public output and absence of all private fields.
func assertJSON(t *testing.T, value any, want string) {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	require.JSONEq(t, want, string(data))
	for _, private := range []string{"PasswordHash", "Token", "PRIVATE_HASH", "PRIVATE_TOKEN"} {
		require.NotContains(t, string(data), private)
	}
}

// TestOneExplicitFields prevents the source's exported private fields from leaking.
func TestOneExplicitFields(t *testing.T) {
	doc, err := One(t.Context(), userFixture(), projectUser)
	require.NoError(t, err)
	assertJSON(t, doc, `{"data":{"id":1,"name":"Ada"}}`)
}

// TestManyExplicitFields preserves application ordering while projecting each item.
func TestManyExplicitFields(t *testing.T) {
	other := userFixture()
	other.ID = 2
	other.Name = "Grace"
	doc, err := Many(t.Context(), []sourceUser{other, userFixture()}, projectUser)
	require.NoError(t, err)
	assertJSON(t, doc, `{"data":[{"id":2,"name":"Grace"},{"id":1,"name":"Ada"}]}`)
}

// TestPaginatedExplicitFields copies only the intended metadata and projected rows.
func TestPaginatedExplicitFields(t *testing.T) {
	doc, err := Paginated(t.Context(), pagination.Page[sourceUser]{Items: []sourceUser{userFixture()}, NextCursor: "next", HasMore: true}, projectUser)
	require.NoError(t, err)
	assertJSON(t, doc, `{"data":[{"id":1,"name":"Ada"}],"page":{"next_cursor":"next","has_more":true}}`)
	empty, err := Paginated(t.Context(), pagination.Page[sourceUser]{}, projectUser)
	require.NoError(t, err)
	assertJSON(t, empty, `{"data":[],"page":{"has_more":false}}`)
}

// TestManyEmpty normalizes absent collections to empty arrays.
func TestManyEmpty(t *testing.T) {
	for _, input := range [][]sourceUser{nil, {}} {
		doc, err := Many(t.Context(), input, projectUser)
		require.NoError(t, err)
		assertJSON(t, doc, `{"data":[]}`)
	}
}

// TestProjectionFailure discards earlier mapped items and stops on a later error.
func TestProjectionFailure(t *testing.T) {
	failure := errors.New("projection")
	calls := 0
	mapper := func(context.Context, int) (string, error) {
		calls++
		if calls == 2 {
			return "", failure
		}
		return "first", nil
	}
	doc, err := Many(t.Context(), []int{1, 2, 3}, mapper)
	require.ErrorIs(t, err, failure)
	require.Equal(t, Document[[]string]{}, doc)
	require.Equal(t, 2, calls)
	calls = 0
	page, err := Paginated(t.Context(), pagination.Page[int]{Items: []int{1, 2, 3}, HasMore: true, NextCursor: "next"}, mapper)
	require.ErrorIs(t, err, failure)
	require.Equal(t, PageDocument[string]{}, page)
	require.Equal(t, 2, calls)
	single, err := One(t.Context(), 1, func(context.Context, int) (string, error) { return "partial", failure })
	require.ErrorIs(t, err, failure)
	require.Equal(t, Document[string]{}, single)
}

// TestProjectionCancellation blocks success after a mapper cancels its request.
func TestProjectionCancellation(t *testing.T) {
	for _, kind := range []string{"one", "many", "page"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			mapper := func(got context.Context, _ int) (int, error) {
				require.Equal(t, ctx, got)
				calls++
				cancel()
				return 42, nil
			}
			switch kind {
			case "one":
				doc, err := One(ctx, 1, mapper)
				require.ErrorIs(t, err, context.Canceled)
				require.Equal(t, Document[int]{}, doc)
			case "many":
				doc, err := Many(ctx, []int{1, 2}, mapper)
				require.ErrorIs(t, err, context.Canceled)
				require.Equal(t, Document[[]int]{}, doc)
			case "page":
				doc, err := Paginated(ctx, pagination.Page[int]{Items: []int{1, 2}}, mapper)
				require.ErrorIs(t, err, context.Canceled)
				require.Equal(t, PageDocument[int]{}, doc)
			}
			require.Equal(t, 1, calls)
			_, err := Many(ctx, []int{1}, mapper)
			require.ErrorIs(t, err, context.Canceled)
			require.Equal(t, 1, calls)
		})
	}
}

// TestInvalidMapper requires explicit projection even when there are no input rows.
func TestInvalidMapper(t *testing.T) {
	_, err := One[int, int](t.Context(), 1, nil)
	require.ErrorIs(t, err, ErrInvalidMapper)
	_, err = Many[int, int](t.Context(), nil, nil)
	require.ErrorIs(t, err, ErrInvalidMapper)
	_, err = Paginated[int, int](t.Context(), pagination.Page[int]{}, nil)
	require.ErrorIs(t, err, ErrInvalidMapper)
}
