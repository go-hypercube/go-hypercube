// Package pagination provides query-independent forward keyset pagination.
package pagination

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrInvalidOptions identifies absent query identity or required callbacks.
	ErrInvalidOptions = errors.New("invalid pagination options")
	// ErrInvalidLimit identifies a page size outside the supported bounds.
	ErrInvalidLimit = errors.New("invalid pagination limit")
	// ErrInvalidCursor identifies malformed or mismatched client cursor data.
	ErrInvalidCursor = errors.New("invalid pagination cursor")
	// ErrInvalidResult identifies results violating the fetch/order/position contract.
	ErrInvalidResult = errors.New("invalid pagination result")
)

// Request selects a forward boundary and maximum number of returned items.
type Request struct {
	// After is empty for the first page, otherwise a previous NextCursor.
	After string
	// Limit defaults to 20 when zero; explicit values must be between 1 and 100.
	Limit int
}

// Page contains application items and forward continuation metadata.
// Project items explicitly before serializing an API response.
type Page[T any] struct {
	// Items contains at most the requested limit, empty rather than nil on success.
	Items []T
	// NextCursor is populated only when a lookahead row proves another page exists.
	NextCursor string
	// HasMore reports whether another row existed when Fetch ran.
	HasMore bool
}

// Options defines an application-owned fetch and total ordering contract.
// All callbacks are required and must honor context and shared-instance concurrency.
// C should be a concrete JSON-encodable value type containing every ordering key.
type Options[T, C any] struct {
	// Scope identifies the query, tenant, filters, and ordering version.
	Scope string
	// Fetch returns up to limit rows strictly after the optional position in
	// Compare order. It must apply authorization independently of the cursor and
	// must not mutate after. Rows and connections remain application-owned.
	Fetch func(context.Context, *C, int) ([]T, error)
	// Position extracts every ordering key, including a unique immutable tie-breaker.
	Position func(T) C
	// Compare returns negative, zero, or positive for traversal order. It must
	// agree with the datastore's collation and null normalization rules.
	Compare func(C, C) int
	// ValidatePosition rejects incomplete or unsupported positions, including client input.
	ValidatePosition func(C) error
}

// Paginator holds immutable options for a forward traversal.
// Construct with New; callbacks must be concurrency safe when sharing an instance.
type Paginator[T, C any] struct {
	// options owns the callback configuration copied during construction.
	options Options[T, C]
}

// New validates the explicit query and ordering contract without fetching data.
func New[T, C any](opts Options[T, C]) (*Paginator[T, C], error) {
	if strings.TrimSpace(opts.Scope) == "" || opts.Fetch == nil || opts.Position == nil || opts.Compare == nil || opts.ValidatePosition == nil {
		return nil, ErrInvalidOptions
	}
	return &Paginator[T, C]{options: opts}, nil
}

// Page fetches one lookahead row and validates strict ordering and advancement.
// Errors return a zero page. Tokens are readable, unsigned positions, never
// authorization. Concurrent inserts/deletes do not provide snapshot semantics.
func (p *Paginator[T, C]) Page(ctx context.Context, req Request) (Page[T], error) {
	var zero Page[T]
	limit := req.Limit
	if limit == 0 {
		limit = 20
	}
	if limit < 1 || limit > 100 {
		return zero, ErrInvalidLimit
	}
	if err := ctx.Err(); err != nil {
		return zero, fmt.Errorf("paginate: %w", err)
	}
	var after *C
	if req.After != "" {
		value, err := decodeCursor(req.After, p.options.Scope, p.options.ValidatePosition)
		if err != nil {
			return zero, err
		}
		after = &value
	}
	rows, err := p.options.Fetch(ctx, after, limit+1)
	if err != nil {
		return zero, fmt.Errorf("fetch page: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return zero, fmt.Errorf("paginate: %w", err)
	}
	if len(rows) > limit+1 {
		return zero, fmt.Errorf("fetch exceeded requested size: %w", ErrInvalidResult)
	}
	previous := after
	var last C
	for i, row := range rows {
		position := p.options.Position(row)
		if p.options.ValidatePosition(position) != nil {
			return zero, fmt.Errorf("invalid row position: %w", ErrInvalidResult)
		}
		if previous != nil && p.options.Compare(*previous, position) >= 0 {
			return zero, fmt.Errorf("rows must strictly advance: %w", ErrInvalidResult)
		}
		previous = &position
		if i < limit {
			last = position
		}
	}
	result := Page[T]{Items: make([]T, 0, min(len(rows), limit)), HasMore: len(rows) > limit}
	result.Items = append(result.Items, rows[:min(len(rows), limit)]...)
	if result.HasMore {
		result.NextCursor, err = encodeCursor(p.options.Scope, last)
		if err != nil {
			return zero, err
		}
	}
	if err := ctx.Err(); err != nil {
		return zero, fmt.Errorf("paginate: %w", err)
	}
	return result, nil
}
