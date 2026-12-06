package engine

import (
	"testing"
	"time"

	rl "github.com/go-hypercube/go-hypercube/ratelimiter"
)

func TestAlgorithms(t *testing.T) {
	for _, a := range []rl.Algorithm{rl.FixedWindow, rl.SlidingWindow, rl.SlidingWindowCounter, rl.TokenBucket, rl.GCRA} {
		t.Run(string(a), func(t *testing.T) {
			p, e := (rl.Policy{Algorithm: a, Limit: 10, Period: time.Second}).Normalize()
			if e != nil {
				t.Fatal(e)
			}
			var s State
			now := int64(10000000)
			r := Advance(p, &s, now, 7)
			if !r.Allowed || r.Remaining != 3 {
				t.Fatal(r)
			}
			r = Advance(p, &s, now, 4)
			if r.Allowed || r.RetryAfter <= 0 || r.Remaining != 3 {
				t.Fatal(r)
			}
			r = Advance(p, &s, now, 3)
			if !r.Allowed || r.Remaining != 0 {
				t.Fatal(r)
			}
			r = Advance(p, &s, now-1, 1)
			if r.Allowed {
				t.Fatal("backward clock restored quota")
			}
			r = Advance(p, &s, now, 11)
			if r.Allowed || r.RetryAfter != -1 {
				t.Fatal(r)
			}
			r = Advance(p, &s, now+2000000, 10)
			if !r.Allowed {
				t.Fatal(r)
			}
		})
	}
}

func TestFractionalRefill(t *testing.T) {
	for _, a := range []rl.Algorithm{rl.TokenBucket, rl.GCRA} {
		p, _ := (rl.Policy{Algorithm: a, Limit: 3, Period: time.Second}).Normalize()
		var s State
		Advance(p, &s, 1000000, 3)
		r := Advance(p, &s, 1100000, 1)
		if r.Allowed || r.RetryAfter != 233334*time.Microsecond {
			t.Fatal(a, r)
		}
		r = Advance(p, &s, 1333334, 1)
		if !r.Allowed {
			t.Fatal(a, r)
		}
	}
}

// TestGCRAFractionalIntervalBurst verifies exact burst accounting and refill timing.
func TestGCRAFractionalIntervalBurst(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int64
		burst int64
		costs []int64
	}{
		{name: "default burst", limit: 11, costs: []int64{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}},
		{name: "sevenths", limit: 7, costs: []int64{1, 1, 1, 1, 1, 1, 1}},
		{name: "weighted", limit: 11, costs: []int64{1, 2, 3, 5}},
		{name: "custom burst", limit: 11, burst: 7, costs: []int64{2, 1, 1, 3}},
		{name: "large burst", limit: 1e9, costs: []int64{1e9 - 2, 1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := (rl.Policy{Algorithm: rl.GCRA, Limit: tc.limit, Period: time.Second, Burst: tc.burst}).Normalize()
			if err != nil {
				t.Fatal(err)
			}
			var s State
			now := int64(1000000)
			for range 2 {
				remaining := p.Capacity()
				for _, cost := range tc.costs {
					remaining -= cost
					r := Advance(p, &s, now, cost)
					if !r.Allowed || r.Remaining != remaining || r.RetryAfter != 0 {
						t.Fatalf("cost %d, want remaining %d: %+v", cost, remaining, r)
					}
				}
				// A full second restores the entire burst for these policies.
				r := Advance(p, &s, now, 1)
				retryMicros := (1000000 + p.Limit - 1) / p.Limit
				if r.Allowed || r.Remaining != 0 || r.RetryAfter != time.Duration(retryMicros)*time.Microsecond {
					t.Fatal(r)
				}
				now += 1000000
			}
			now -= 1000000
			retryMicros := (1000000 + p.Limit - 1) / p.Limit
			r := Advance(p, &s, now+retryMicros-1, 1)
			if r.Allowed || r.Remaining != 0 || r.RetryAfter != time.Microsecond {
				t.Fatal("admitted before refill", r)
			}
			r = Advance(p, &s, now+retryMicros, 1)
			if !r.Allowed || r.RetryAfter != 0 {
				t.Fatal("rejected after refill", r)
			}
		})
	}
}

func TestSlidingBoundary(t *testing.T) {
	p, _ := (rl.Policy{Algorithm: rl.SlidingWindow, Limit: 5, Period: time.Second}).Normalize()
	var s State
	Advance(p, &s, 1000000, 2)
	Advance(p, &s, 1500000, 3)
	r := Advance(p, &s, 2000000, 3)
	if r.Allowed || r.Remaining != 2 || r.RetryAfter != 500*time.Millisecond {
		t.Fatal(r)
	}
	r = Advance(p, &s, 2500000, 5)
	if !r.Allowed {
		t.Fatal(r)
	}
}
