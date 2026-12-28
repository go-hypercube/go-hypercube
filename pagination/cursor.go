package pagination

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
)

// maxCursorBytes bounds encoded input and output before base64 decoding.
const maxCursorBytes = 4096

// cursorEnvelope retains concrete position types during decoding.
type cursorEnvelope[C any] struct {
	// Version identifies the wire format.
	Version int `json:"version"`
	// Scope ties the position to an application-owned query identity.
	Scope string `json:"scope"`
	// Position distinguishes missing/null input from legitimate zero-valued keys.
	Position *C `json:"position"`
}

// decodeCursor validates the envelope without exposing untrusted values in errors.
func decodeCursor[C any](token, scope string, validate func(C) error) (C, error) {
	var zero C
	if len(token) > maxCursorBytes {
		return zero, ErrInvalidCursor
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil {
		return zero, ErrInvalidCursor
	}
	var envelope cursorEnvelope[C]
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&envelope); err != nil {
		return zero, ErrInvalidCursor
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return zero, ErrInvalidCursor
	}
	if envelope.Version != 1 || envelope.Scope != scope || envelope.Position == nil || validate(*envelope.Position) != nil {
		return zero, ErrInvalidCursor
	}
	return *envelope.Position, nil
}

// encodeCursor emits a bounded envelope, rejecting positions that encode as null.
func encodeCursor[C any](scope string, position C) (string, error) {
	raw, err := json.Marshal(position)
	if err != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", ErrInvalidResult
	}
	positionJSON := json.RawMessage(raw)
	envelope := cursorEnvelope[json.RawMessage]{Version: 1, Scope: scope, Position: &positionJSON}
	data, err := json.Marshal(envelope)
	if err != nil || base64.RawURLEncoding.EncodedLen(len(data)) > maxCursorBytes {
		return "", ErrInvalidResult
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}
