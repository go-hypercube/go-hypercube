package ratelimiter

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPolicyValidation(t *testing.T) {
	for _, p := range []Policy{{}, {Algorithm: FixedWindow, Limit: 1, Period: time.Second, Burst: 1}, {Algorithm: TokenBucket, Limit: 1, Period: time.Nanosecond}, {Algorithm: TokenBucket, Limit: 1, Period: 24 * time.Hour, Burst: 2}, {Algorithm: "custom", Limit: 1, Period: time.Second}} {
		if _, e := p.Normalize(); !errors.Is(e, ErrInvalidPolicy) {
			t.Fatal(p, e)
		}
	}
	p, e := (Policy{Algorithm: TokenBucket, Limit: 3, Period: time.Second}).Normalize()
	if e != nil || p.Burst != 3 {
		t.Fatal(p, e)
	}
	if p.Scope("a") == p.Scope("b") {
		t.Fatal("namespace collision")
	}
	q := p
	q.Limit++
	if p.Scope("a") == q.Scope("a") {
		t.Fatal("policy collision")
	}
}

func TestFunc(t *testing.T) {
	want := errors.New("custom")
	ctx := t.Context()
	f := Func(func(got context.Context, key string, cost int64) (Result, error) {
		if got != ctx || key != "k" || cost != 3 {
			t.Fatal("arguments changed")
		}
		return Result{Limit: -1, Remaining: -1, RetryAfter: -1}, want
	})
	r, e := f.Allow(ctx, "k", 3)
	if !errors.Is(e, want) || r.Limit != -1 {
		t.Fatal(r, e)
	}
}
