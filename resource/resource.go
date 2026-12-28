// Package resource projects application values into explicitly selected API DTOs.
// Helpers return ordinary data for any JSON encoder, including web.Context.JSON.
package resource

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-hypercube/go-hypercube/pagination"
)

// ErrInvalidMapper identifies a missing explicit projection callback.
var ErrInvalidMapper = errors.New("resource mapper is required")

// Mapper selects the output fields for one source value. Use a dedicated DTO;
// returning source models, including nested models, can expose their fields.
type Mapper[T, R any] func(context.Context, T) (R, error)

// Document wraps an explicitly mapped response value.
type Document[R any] struct {
	// Data contains only the mapper's output.
	Data R `json:"data"`
}

// PageInfo contains public forward pagination metadata.
type PageInfo struct {
	// NextCursor is absent on terminal pages.
	NextCursor string `json:"next_cursor,omitempty"`
	// HasMore reports whether a lookahead row existed.
	HasMore bool `json:"has_more"`
}

// PageDocument combines explicitly mapped items with pagination metadata.
type PageDocument[R any] struct {
	// Data preserves input order and encodes empty collections as arrays.
	Data []R `json:"data"`
	// Page contains continuation metadata without the original source values.
	Page PageInfo `json:"page"`
}

// One maps one value before returning a response envelope. Errors, including
// cancellation after a successful mapper, return the zero document.
func One[T, R any](ctx context.Context, source T, mapper Mapper[T, R]) (Document[R], error) {
	var zero Document[R]
	if mapper == nil {
		return zero, ErrInvalidMapper
	}
	if err := ctx.Err(); err != nil {
		return zero, fmt.Errorf("project resource: %w", err)
	}
	result, err := mapper(ctx, source)
	if err != nil {
		return zero, fmt.Errorf("project resource: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return zero, fmt.Errorf("project resource: %w", err)
	}
	return Document[R]{Data: result}, nil
}

// Many synchronously projects items in input order and stops on the first error.
// No partial data is returned. Mappers must honor context and perform their own
// authorization. Helpers do not load relationships or recover application panics.
func Many[T, R any](ctx context.Context, source []T, mapper Mapper[T, R]) (Document[[]R], error) {
	var zero Document[[]R]
	if mapper == nil {
		return zero, ErrInvalidMapper
	}
	if err := ctx.Err(); err != nil {
		return zero, fmt.Errorf("project collection: %w", err)
	}
	data := make([]R, 0, len(source))
	for i, item := range source {
		mapped, err := One(ctx, item, mapper)
		if err != nil {
			return zero, fmt.Errorf("project item %d: %w", i, err)
		}
		data = append(data, mapped.Data)
	}
	if err := ctx.Err(); err != nil {
		return zero, fmt.Errorf("project collection: %w", err)
	}
	return Document[[]R]{Data: data}, nil
}

// Paginated projects a page's items and copies only public continuation metadata.
// Projection completes before an HTTP caller should begin writing its response.
func Paginated[T, R any](ctx context.Context, source pagination.Page[T], mapper Mapper[T, R]) (PageDocument[R], error) {
	data, err := Many(ctx, source.Items, mapper)
	if err != nil {
		return PageDocument[R]{}, err
	}
	return PageDocument[R]{Data: data.Data, Page: PageInfo{NextCursor: source.NextCursor, HasMore: source.HasMore}}, nil
}
