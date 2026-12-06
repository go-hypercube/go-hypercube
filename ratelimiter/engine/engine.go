// Package engine implements deterministic policy transitions for driver authors.
// Callers must serialize the complete read, Advance, and write operation.
package engine

import (
	"math"
	"time"

	rl "github.com/go-hypercube/go-hypercube/ratelimiter"
)

// Event is accepted weighted usage at microsecond timestamp At.
type Event struct {
	// At is Unix microseconds.
	At int64
	// Cost is accepted usage.
	Cost int64
}

// State is the portable storage representation, versioned by the driver schema.
type State struct {
	// Revision uniquely identifies a distributed transition for retry deduplication.
	Revision string

	// Last clamps backward clock movement.
	Last int64
	// Window is the epoch-aligned current window start.
	Window int64
	// Current and Previous are window usage counters.
	Current  int64
	Previous int64
	// Tokens is fractional token capacity.
	Tokens float64
	// Debt is GCRA's outstanding usage in fractional cost units.
	Debt float64
	// Events holds exact sliding-window usage.
	Events []Event
	// Expires is the earliest safe time to discard the state.
	Expires int64
	// Initialized distinguishes a new bucket from an exhausted bucket.
	Initialized bool
}

// Advance applies one validated positive-cost request using a normalized policy.
// It mutates state, including on rejection for time advancement and pruning.
func Advance(p rl.Policy, s *State, now, cost int64) rl.Result {
	if now < s.Last {
		now = s.Last
	}
	period := int64(p.Period / time.Microsecond)
	elapsed := now - s.Last
	if !s.Initialized {
		s.Tokens = float64(p.Capacity())
		elapsed = 0
		s.Initialized = true
	}
	s.Last = now
	cap := p.Capacity()
	if cost > cap {
		cost = cap + 1
	}
	result := rl.Result{Limit: cap, RetryAfter: -1}
	available := float64(0)
	retry := float64(0)
	switch p.Algorithm {
	case rl.FixedWindow, rl.SlidingWindowCounter:
		start := now / period * period
		if start != s.Window {
			s.Previous = 0
			if start == s.Window+period {
				s.Previous = s.Current
			}
			s.Current = 0
			s.Window = start
		}
		used := float64(s.Current)
		if p.Algorithm == rl.SlidingWindowCounter {
			used += float64(s.Previous) * float64(period-(now-start)) / float64(period)
		}
		available = math.Max(0, float64(cap)-used)
		if float64(cost) <= available {
			s.Current += cost
			result.Allowed = true
			available -= float64(cost)
		} else {
			retry = float64(start + period - now)
			if p.Algorithm == rl.SlidingWindowCounter {
				if s.Previous > 0 && s.Current+cost <= cap {
					retry = (float64(cost) - available) * float64(period) / float64(s.Previous)
				} else if s.Current > 0 {
					retry += math.Max(0, float64(s.Current+cost-cap)) * float64(period) / float64(s.Current)
				}
			}
		}
		s.Expires = start + period
		if p.Algorithm == rl.SlidingWindowCounter {
			s.Expires += period
		}
	case rl.SlidingWindow:
		live := s.Events[:0]
		var used int64
		for _, e := range s.Events {
			if e.At > now-period {
				live = append(live, e)
				used += e.Cost
			}
		}
		s.Events = live
		available = float64(cap - used)
		if cost <= cap-used {
			s.Events = append(s.Events, Event{now, cost})
			result.Allowed = true
			available -= float64(cost)
		} else {
			need := used + cost - cap
			for _, e := range s.Events {
				need -= e.Cost
				if need <= 0 {
					retry = float64(e.At + period - now)
					break
				}
			}
		}
		s.Expires = now
		if len(s.Events) > 0 {
			s.Expires = s.Events[len(s.Events)-1].At + period
		}
	case rl.TokenBucket:
		rate := float64(p.Limit) / float64(period)
		s.Tokens = math.Min(float64(cap), s.Tokens+float64(elapsed)*rate)
		available = s.Tokens
		if float64(cost) <= available {
			s.Tokens -= float64(cost)
			available = s.Tokens
			result.Allowed = true
		} else {
			retry = (float64(cost) - available) / rate
		}
		s.Expires = now + int64(math.Ceil((float64(cap)-s.Tokens)/rate))
	case rl.GCRA:
		interval := float64(period) / float64(p.Limit)
		// Accumulate integer costs rather than fractional intervals so a burst
		// at one timestamp consumes exactly its configured capacity.
		s.Debt = math.Max(0, s.Debt-float64(elapsed)*float64(p.Limit)/float64(period))
		available = math.Max(0, float64(cap)-s.Debt)
		if float64(cost) <= available {
			s.Debt += float64(cost)
			available = math.Max(0, float64(cap)-s.Debt)
			result.Allowed = true
		} else {
			retry = (float64(cost) - available) * interval
		}
		s.Expires = now + int64(math.Ceil(s.Debt*interval))
	}
	result.Remaining = int64(math.Floor(available))
	if result.Allowed {
		result.RetryAfter = 0
	} else if cost <= cap {
		result.RetryAfter = time.Duration(math.Max(1, math.Ceil(retry))) * time.Microsecond
	}
	return result
}
