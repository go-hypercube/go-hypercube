package engine

import (
	"testing"
	"time"
)

func TestFixedResult(t *testing.T) {
	for _, c := range []struct {
		used, applied, cost int64
		allowed             bool
		retry               time.Duration
	}{
		{8, 8, 8, true, 0}, {8, 0, 3, false, 17 * time.Microsecond}, {10, 2, 2, true, 0}, {8, 0, 11, false, -1},
	} {
		r, err := FixedResult([]int64{c.used, c.applied, 17}, 10, c.cost)
		if err != nil || r.Limit != 10 || r.Remaining != 10-c.used || r.Allowed != c.allowed || r.RetryAfter != c.retry {
			t.Fatalf("cost %d: %+v, %v", c.cost, r, err)
		}
	}
}
