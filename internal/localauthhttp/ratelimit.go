package localauthhttp

import (
	"golang.org/x/time/rate"
)

// RateLimiter gates login attempts. Allow reports whether the attempt identified
// by key is permitted right now; a false result means the caller must refuse the
// attempt (HTTP 429) without touching the credential store.
//
// The key lets an implementation rate limit per client (for example per source
// IP). The shipped implementation is a single global token bucket and ignores
// the key; a per-key limiter with bounded state and expiry is a later hardening.
type RateLimiter interface {
	Allow(key string) bool
}

// globalRateLimiter is a RateLimiter backed by one token bucket shared by all
// keys. It bounds the aggregate login rate of the process, which together with
// the per-account lockout in the local authentication core is the first line of
// brute-force defense.
type globalRateLimiter struct {
	limiter *rate.Limiter
}

// NewGlobalRateLimiter returns a RateLimiter allowing rps events per second with
// the given burst. Both must be positive.
func NewGlobalRateLimiter(rps rate.Limit, burst int) (RateLimiter, error) {
	if rps <= 0 || burst <= 0 {
		return nil, errInvalidRateLimit
	}
	return &globalRateLimiter{limiter: rate.NewLimiter(rps, burst)}, nil
}

func (l *globalRateLimiter) Allow(string) bool {
	return l.limiter.Allow()
}
