package auth

import (
	"context"
	"fmt"
	"time"

	rl "github.com/go-hypercube/go-hypercube/ratelimiter"
)

// rateLimitTimeout bounds a single backend admission when the caller has no earlier deadline.
const rateLimitTimeout = 5 * time.Second

// rateLimiters holds the four independent, reusable authentication budgets.
type rateLimiters struct {
	// ip bounds source requests, including grant-scoped password confirmation.
	ip rl.Limiter
	// identifier bounds requests for a login identity or account confirmation.
	identifier rl.Limiter
	// enrollment bounds MFA enrollment confirmation attempts per account.
	enrollment rl.Limiter
	// resend bounds sends per destination and identifier changes per account.
	resend rl.Limiter
}

// rateLimitRule pairs a stable storage namespace with its immutable policy.
type rateLimitRule struct {
	// namespace isolates rules even when their policies match.
	namespace string
	// policy defines the rule's rate and algorithm.
	policy rl.Policy
}

// rateLimitRules derives rules in the same order as the rateLimiters fields.
func (o Options) rateLimitRules() [4]rateLimitRule {
	return [4]rateLimitRule{
		{"auth/ip", rl.Policy{Algorithm: rl.FixedWindow, Limit: int64(o.IPAttempts), Period: time.Minute}},
		{"auth/identifier", rl.Policy{Algorithm: rl.FixedWindow, Limit: int64(o.IdentifierAttempts), Period: time.Minute}},
		{"auth/mfa-enroll", rl.Policy{Algorithm: rl.FixedWindow, Limit: int64(o.ChallengeAttempts), Period: time.Minute}},
		{"auth/resend", rl.Policy{Algorithm: rl.SlidingWindow, Limit: 1, Period: o.ResendCooldown}},
	}
}

// newRateLimiters constructs each rule without performing admissions or starting workers.
func (o Options) newRateLimiters() (rateLimiters, error) {
	var rates rateLimiters
	destinations := []*rl.Limiter{&rates.ip, &rates.identifier, &rates.enrollment, &rates.resend}
	for i, rule := range o.rateLimitRules() {
		policy, err := rule.policy.Normalize()
		if err != nil {
			return rateLimiters{}, fmt.Errorf("auth: %s policy: %w", rule.namespace, err)
		}
		limiter, err := o.NewRateLimiter(rule.namespace, policy)
		if err != nil {
			return rateLimiters{}, fmt.Errorf("auth: construct %s limiter: %w", rule.namespace, err)
		}
		if nilValue(limiter) {
			return rateLimiters{}, fmt.Errorf("%w: nil %s limiter", ErrInvalidInput, rule.namespace)
		}
		*destinations[i] = limiter
	}
	return rates, nil
}

// limit admits one attempt independently of auth transactions, without retry or refund.
func limit(ctx context.Context, limiter rl.Limiter, key string) error {
	ctx, cancel := context.WithTimeout(ctx, rateLimitTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	result, err := limiter.Allow(ctx, key, 1)
	if err != nil {
		return fmt.Errorf("auth: rate limiter admission: %w", err)
	}
	if !result.Allowed {
		return ErrRateLimited
	}
	return nil
}

// loginLimits applies source and identity limits in order, retaining admitted quota.
func (s *Service) loginLimits(ctx context.Context, key, ip string) error {
	if err := limit(ctx, s.rates.ip, "ip:"+ip); err != nil {
		return err
	}
	return limit(ctx, s.rates.identifier, "login:"+key)
}
