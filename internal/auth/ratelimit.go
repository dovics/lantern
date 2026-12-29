package auth

import (
	"sync"
	"time"
)

// RateLimiter is an in-memory per-IP login failure limiter: after maxFailures
// failures within window, further attempts are rejected until the oldest
// failure ages out. A successful login clears the counter.
type RateLimiter struct {
	mu        sync.Mutex
	window    time.Duration
	maxFailed int
	fails     map[string][]time.Time
	now       func() time.Time
}

// NewRateLimiter returns a limiter allowing maxFailed failures per window.
func NewRateLimiter(maxFailed int, window time.Duration) *RateLimiter {
	if maxFailed <= 0 {
		maxFailed = 5
	}
	if window <= 0 {
		window = 15 * time.Minute
	}
	return &RateLimiter{
		window:    window,
		maxFailed: maxFailed,
		fails:     make(map[string][]time.Time),
		now:       time.Now,
	}
}

// Allow reports whether an attempt from ip is permitted. When blocked it also
// returns how long until the next attempt is allowed (for Retry-After).
func (l *RateLimiter) Allow(ip string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	times := l.pruneLocked(ip, now)
	if len(times) >= l.maxFailed {
		retry := times[0].Add(l.window).Sub(now)
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}
	return true, 0
}

// Fail records a failed attempt for ip.
func (l *RateLimiter) Fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	times := l.pruneLocked(ip, now)
	times = append(times, now)
	l.fails[ip] = times
}

// Success clears failures for ip.
func (l *RateLimiter) Success(ip string) {
	l.mu.Lock()
	delete(l.fails, ip)
	l.mu.Unlock()
}

// pruneLocked drops entries older than the window and returns the live ones.
func (l *RateLimiter) pruneLocked(ip string, now time.Time) []time.Time {
	times := l.fails[ip]
	cutoff := now.Add(-l.window)
	keep := times[:0]
	for _, t := range times {
		if t.After(cutoff) {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(l.fails, ip)
		return nil
	}
	l.fails[ip] = keep
	return keep
}
