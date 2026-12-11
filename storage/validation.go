package storage

import (
	"fmt"
	"maps"
	"mime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MinPartSize is the minimum nonfinal multipart part size.
	MinPartSize int64 = 5 << 20
	// MaxPartSize is the maximum single part or signed single PUT size.
	MaxPartSize int64 = 5 << 30
	// MaxParts is the largest accepted multipart part number.
	MaxParts = 10000
)

// ValidateKey enforces relative, slash-separated portable keys without cleaning
// user input. Keys are valid UTF-8, at most 1024 bytes, and have no control runes.
func ValidateKey(key string) error {
	if key == "" || len(key) > 1024 || !utf8.ValidString(key) || strings.Contains(key, "\\") || strings.ContainsFunc(key, unicode.IsControl) {
		return ErrInvalidKey
	}
	for part := range strings.SplitSeq(key, "/") {
		if part == "" || part == "." || part == ".." {
			return ErrInvalidKey
		}
	}
	return nil
}

// Normalize validates and detaches object attributes without modifying the caller.
func (o PutOptions) Normalize() (PutOptions, error) {
	if o.ContentType == "" {
		o.ContentType = "application/octet-stream"
	}
	if !utf8.ValidString(o.ContentType) || strings.TrimSpace(o.ContentType) != o.ContentType || strings.ContainsFunc(o.ContentType, func(c rune) bool {
		return c < 32 && c != '\t' || c == 127
	}) {
		return PutOptions{}, ErrInvalidOptions
	}
	mediaType, _, err := mime.ParseMediaType(o.ContentType)
	if err != nil || !strings.Contains(mediaType, "/") {
		return PutOptions{}, fmt.Errorf("%w: content type", ErrInvalidOptions)
	}
	metadata := make(map[string]string, len(o.Metadata))
	size := 0
	for key, value := range o.Metadata {
		if key == "" {
			return PutOptions{}, ErrInvalidOptions
		}
		for _, c := range key {
			valid := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)
			if !valid {
				return PutOptions{}, fmt.Errorf("%w: metadata key", ErrInvalidOptions)
			}
		}
		key = strings.ToLower(key)
		if _, duplicate := metadata[key]; duplicate {
			return PutOptions{}, fmt.Errorf("%w: metadata collision", ErrInvalidOptions)
		}
		for _, c := range value {
			if c < 32 || c > 126 {
				return PutOptions{}, fmt.Errorf("%w: metadata value", ErrInvalidOptions)
			}
		}
		if strings.Trim(value, " ") != value {
			return PutOptions{}, fmt.Errorf("%w: metadata boundary whitespace", ErrInvalidOptions)
		}
		size += len(key) + len(value)
		if size > 2048 {
			return PutOptions{}, fmt.Errorf("%w: metadata exceeds 2 KiB", ErrInvalidOptions)
		}
		metadata[key] = value
	}
	o.Metadata = metadata
	return o, nil
}

// Clone returns detached object attributes safe to modify independently.
func (i ObjectInfo) Clone() ObjectInfo { i.Metadata = maps.Clone(i.Metadata); return i }

// Normalize validates prefix and supplies the page-size default.
func (o ListOptions) Normalize() (ListOptions, error) {
	if len(o.Prefix) > 1024 || !utf8.ValidString(o.Prefix) {
		return o, ErrInvalidOptions
	}
	var err error
	o.Limit, err = pageLimit(o.Limit)
	return o, err
}

// Normalize validates and supplies the part page-size default.
func (o PartListOptions) Normalize() (PartListOptions, error) {
	var err error
	o.Limit, err = pageLimit(o.Limit)
	return o, err
}

// pageLimit enforces the shared bounded-page contract.
func pageLimit(limit int) (int, error) {
	if limit == 0 {
		return 100, nil
	}
	if limit < 1 || limit > 1000 {
		return 0, ErrInvalidOptions
	}
	return limit, nil
}

// ValidateExpiry rejects unspecified, fractional, or excessive signature lifetimes.
func ValidateExpiry(expiry time.Duration) error {
	if expiry < time.Second || expiry > 7*24*time.Hour || expiry%time.Second != 0 {
		return ErrInvalidOptions
	}
	return nil
}

// ValidateUpload checks the portable portion of an upload reference. Drivers must
// additionally verify that the ID belongs to this key and store.
func ValidateUpload(upload Upload) error {
	if err := ValidateKey(upload.Key); err != nil {
		return err
	}
	if upload.ID == "" {
		return ErrUploadNotFound
	}
	return nil
}

// ValidatePartNumber checks the inclusive [1, 10000] part-number range.
func ValidatePartNumber(number int) error {
	if number < 1 || number > MaxParts {
		return ErrInvalidPart
	}
	return nil
}

// ValidateCompletedParts requires nonempty, contiguous ascending parts and ETags.
// Drivers additionally verify accepted part identities and nonfinal part sizes.
func ValidateCompletedParts(parts []CompletedPart) error {
	if len(parts) == 0 || len(parts) > MaxParts {
		return ErrInvalidPart
	}
	for i, part := range parts {
		if part.Number != i+1 || part.ETag == "" {
			return ErrInvalidPart
		}
	}
	return nil
}
