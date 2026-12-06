package engine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	rl "github.com/go-hypercube/go-hypercube/ratelimiter"
)

func TestRedisConflictsAndErrors(t *testing.T) {
	p, _ := (rl.Policy{Algorithm: rl.FixedWindow, Limit: 2, Period: time.Second}).Normalize()
	raw := ""
	reads, commits := 0, 0
	read := func(context.Context, string) (string, int64, error) { reads++; return raw, 1000000, nil }
	commit := func(_ context.Context, _ string, old, next string, _ int64) (bool, error) {
		commits++
		if commits == 1 {
			var s State
			Advance(p, &s, 1000000, 1)
			data, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			raw = string(data)
			return false, nil
		}
		if raw != old {
			t.Fatal("unexpected CAS state")
		}
		raw = next
		return true, nil
	}
	r, e := RedisAllow(t.Context(), "key", 1, p, read, commit)
	if e != nil || !r.Allowed || r.Remaining != 0 || reads != 2 || commits != 2 {
		t.Fatal(r, e, reads, commits)
	}
	failure := errors.New("unknown write outcome")
	commits = 0
	_, e = RedisAllow(t.Context(), "key", 1, p, read, func(context.Context, string, string, string, int64) (bool, error) { commits++; return false, failure })
	if !errors.Is(e, failure) || commits != 1 {
		t.Fatal(e, commits)
	}
}

func TestHugeCost(t *testing.T) {
	for _, a := range []rl.Algorithm{rl.FixedWindow, rl.SlidingWindow, rl.SlidingWindowCounter, rl.TokenBucket, rl.GCRA} {
		p, _ := (rl.Policy{Algorithm: a, Limit: 5, Period: time.Second}).Normalize()
		var s State
		r := Advance(p, &s, 1000000, 1<<63-1)
		if r.Allowed || r.Remaining != 5 || r.RetryAfter != -1 {
			t.Fatal(a, r)
		}
	}
}
