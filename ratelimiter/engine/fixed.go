package engine

import (
	"fmt"
	"time"

	rl "github.com/go-hypercube/go-hypercube/ratelimiter"
)

// FixedScript returns usage, applied cost and microseconds until epoch-aligned rollover.
const FixedScript = `
local t = redis.call('TIME')
local now = t[1]*1000000 + tonumber(t[2])
local period = tonumber(ARGV[3])
local delay = period - now % period
local finish = (now + delay)/1000
local result = redis.call('INCREX', KEYS[1], 'BYINT', ARGV[1], 'UBOUND', ARGV[2], 'PXAT', string.format('%.0f',finish))
return {result[1], result[2], delay}
`

// FixedResult translates a bounded increment into an admission decision.
func FixedResult(reply []int64, limit, cost int64) (rl.Result, error) {
	if len(reply) != 3 {
		return rl.Result{}, fmt.Errorf("ratelimiter: invalid INCREX script reply")
	}
	r := rl.Result{Allowed: reply[1] == cost, Limit: limit, Remaining: limit - reply[0]}
	if cost > limit {
		r.RetryAfter = -1
	} else if !r.Allowed {
		r.RetryAfter = time.Duration(reply[2]) * time.Microsecond
	}
	return r, nil
}
