package config

import (
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/go-hypercube/go-hypercube/appkey"
)

// AppKeys explicitly loads persistent current and retained masters without changing the environment.
func AppKeys(c Config) (*appkey.Ring, error) {
	if c == nil {
		return nil, fmt.Errorf("APP_KEY: %w", appkey.ErrInvalid)
	}
	decode := func(raw string) ([]byte, error) {
		key, err := base64.StdEncoding.Strict().DecodeString(raw)
		if err != nil || len(key) != 32 || base64.StdEncoding.EncodeToString(key) != raw {
			return nil, appkey.ErrInvalid
		}
		return key, nil
	}
	key, err := decode(c.ReadString("APP_KEY"))
	if err != nil {
		return nil, fmt.Errorf("APP_KEY: %w", appkey.ErrInvalid)
	}
	var previous [][]byte
	if raw, ok := c.Lookup("APP_PREVIOUS_KEYS"); ok {
		var values []string
		if err = json.Unmarshal([]byte(raw), &values); err != nil || values == nil || len(values) > 8 {
			return nil, fmt.Errorf("APP_PREVIOUS_KEYS: %w", appkey.ErrInvalid)
		}
		for _, v := range values {
			k, e := decode(v)
			if e != nil {
				return nil, fmt.Errorf("APP_PREVIOUS_KEYS: %w", appkey.ErrInvalid)
			}
			previous = append(previous, k)
		}
	}
	ring, err := appkey.New(key, previous...)
	if err != nil {
		return nil, fmt.Errorf("APP_KEY/APP_PREVIOUS_KEYS: %w", appkey.ErrInvalid)
	}
	return ring, nil
}
