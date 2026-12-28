package jobpayload

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/go-hypercube/go-hypercube/config"
	payload "github.com/go-hypercube/go-hypercube/job/payload"
)

// payloadOptions reads only JOB_PAYLOAD_REQUIRE_ALL, JOB_PAYLOAD_ACTIVE_KEY_ID,
// and JOB_PAYLOAD_KEYS. Diagnostics never include supplied values.
func payloadOptions(c config.Config) (*payload.Protector, error) {
	var op payload.Options
	if c == nil {
		return payload.New(op)
	}
	if s, ok := c.Lookup("JOB_PAYLOAD_REQUIRE_ALL"); ok {
		v, err := strconv.ParseBool(s)
		if err != nil {
			return nil, fmt.Errorf("JOB_PAYLOAD_REQUIRE_ALL: %w", payload.ErrInvalidOptions)
		}
		op.RequireAll = v
	}
	active, hasActive := c.Lookup("JOB_PAYLOAD_ACTIVE_KEY_ID")
	raw, hasKeys := c.Lookup("JOB_PAYLOAD_KEYS")
	if hasActive != hasKeys || (hasActive && active == "") {
		return nil, fmt.Errorf("JOB_PAYLOAD_ACTIVE_KEY_ID/JOB_PAYLOAD_KEYS: %w", payload.ErrInvalidOptions)
	}
	op.ActiveKeyID = active
	if hasKeys {
		keys, err := parseKeys(raw)
		if err != nil {
			return nil, fmt.Errorf("JOB_PAYLOAD_KEYS: %w", payload.ErrInvalidOptions)
		}
		op.Keys = keys
	}
	return payload.New(op)
}

// parseKeys rejects duplicate IDs and trailing JSON without exposing input.
func parseKeys(raw string) (map[string][]byte, error) {
	d := json.NewDecoder(bytes.NewBufferString(raw))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, payload.ErrInvalidOptions
	}
	keys := map[string][]byte{}
	for d.More() {
		t, err = d.Token()
		if err != nil {
			return nil, payload.ErrInvalidOptions
		}
		id, ok := t.(string)
		if !ok {
			return nil, payload.ErrInvalidOptions
		}
		if _, ok := keys[id]; ok {
			return nil, payload.ErrInvalidOptions
		}
		var value string
		if d.Decode(&value) != nil {
			return nil, payload.ErrInvalidOptions
		}
		key, err := base64.StdEncoding.Strict().DecodeString(value)
		if err != nil || base64.StdEncoding.EncodeToString(key) != value {
			return nil, payload.ErrInvalidOptions
		}
		keys[id] = key
	}
	if _, err = d.Token(); err != nil {
		return nil, payload.ErrInvalidOptions
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, payload.ErrInvalidOptions
	}
	return keys, nil
}
