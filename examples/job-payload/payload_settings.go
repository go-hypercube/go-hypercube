package jobpayload

import (
	"fmt"
	"strconv"

	"github.com/go-hypercube/go-hypercube/config"
	"github.com/go-hypercube/go-hypercube/job/payload"
)

// payloadOptions explicitly derives job protection from persistent application masters.
func payloadOptions(c config.Config) (*payload.Protector, error) {
	if c == nil {
		return payload.New(payload.Options{})
	}
	required := false
	if raw, ok := c.Lookup("JOB_PAYLOAD_REQUIRE_ALL"); ok {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("JOB_PAYLOAD_REQUIRE_ALL: %w", payload.ErrInvalidOptions)
		}
		required = v
	}
	masters, err := config.AppKeys(c)
	if err != nil {
		return nil, err
	}
	keys, err := masters.Derive("job-payload")
	if err != nil {
		return nil, err
	}
	return payload.FromKeys(keys, required)
}
