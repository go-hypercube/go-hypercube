package engine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strconv"

	rl "github.com/go-hypercube/go-hypercube/ratelimiter"
)

// ReadScript atomically reads state and authoritative server time.
const ReadScript = `local t=redis.call('TIME'); return {redis.call('GET',KEYS[1]) or '', t[1], t[2]}`

// CommitScript conditionally replaces exactly the observed state. A failed CAS
// never consumes quota, so retrying a conflict is safe. Transport errors are not retried.
const CommitScript = `local old=redis.call('GET',KEYS[1]) or ''; if old==ARGV[2] then return 1 end; if old~=ARGV[1] then return 0 end; redis.call('SET',KEYS[1],ARGV[2]); redis.call('PEXPIREAT',KEYS[1],ARGV[3]); return 1`

// RedisRead executes ReadScript, returning encoded state and Unix microseconds.
type RedisRead func(context.Context, string) (string, int64, error)

// RedisCommit executes CommitScript, returning whether comparison succeeded.
type RedisCommit func(context.Context, string, string, string, int64) (bool, error)

// RedisAllow runs optimistic atomic admission. Conflicts are retried only after
// the server proves no write occurred. The context bounds contention retries.
func RedisAllow(ctx context.Context, key string, cost int64, p rl.Policy, read RedisRead, commit RedisCommit) (rl.Result, error) {
	if cost <= 0 {
		return rl.Result{}, rl.ErrInvalidCost
	}
	for {
		if err := ctx.Err(); err != nil {
			return rl.Result{}, err
		}
		raw, now, err := read(ctx, key)
		if err != nil {
			return rl.Result{}, fmt.Errorf("ratelimiter read: %w", err)
		}
		var s State
		if raw != "" {
			if err = json.Unmarshal([]byte(raw), &s); err != nil {
				return rl.Result{}, fmt.Errorf("ratelimiter decode: %w", err)
			}
		}
		result := Advance(p, &s, now, cost)
		s.Revision = rand.Text()
		encoded, err := json.Marshal(s)
		if err != nil {
			return rl.Result{}, err
		}
		ok, err := commit(ctx, key, raw, string(encoded), (s.Expires+999)/1000)
		if err != nil {
			return rl.Result{}, fmt.Errorf("ratelimiter commit: %w", err)
		}
		if ok {
			return result, nil
		}
	}
}

// ParseTime combines Redis TIME's decimal seconds and microseconds.
func ParseTime(seconds, micros string) (int64, error) {
	s, e := strconv.ParseInt(seconds, 10, 64)
	if e != nil {
		return 0, e
	}
	u, e := strconv.ParseInt(micros, 10, 64)
	return s*1000000 + u, e
}
