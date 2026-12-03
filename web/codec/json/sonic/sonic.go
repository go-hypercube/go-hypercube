// Package sonic adapts ByteDance Sonic to Hypercube's JSON codec contract.
// New reports unsupported targets instead of silently selecting encoding/json.
package sonic

import "errors"

// ErrUnsupported means the target cannot use the pinned Sonic implementation.
var ErrUnsupported = errors.New("sonic JSON codec is unsupported on this target")
