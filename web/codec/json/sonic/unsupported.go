//go:build !(amd64 || arm64) || !(linux || darwin || windows) || go1.28

package sonic

import jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"

// New returns ErrUnsupported on targets outside the pinned Sonic support window.
func New() (jsoncodec.Codec, error) { return nil, ErrUnsupported }
