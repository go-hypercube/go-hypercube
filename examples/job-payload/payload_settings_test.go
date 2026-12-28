package jobpayload

import (
	"testing"

	"github.com/go-hypercube/go-hypercube/config"
)

// TestPayloadSettings rejects malformed and duplicate example key data.
func TestPayloadSettings(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `{}`, `{"a":"AA==","a":"AA=="}`, `{"a":1}`, `{"a":"!"}`, `{} {}`} {
		c, err := config.NewEnvConfigFromString("JOB_PAYLOAD_ACTIVE_KEY_ID=a\nJOB_PAYLOAD_KEYS=" + raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = payloadOptions(c); err == nil {
			t.Fatal("accepted invalid key data")
		}
	}
}
