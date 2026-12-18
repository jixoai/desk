package auth

import (
	"sync"
	"time"
)

// Limiter implements the contract's pairing/auth rate limits:
// at most 5 attempts per minute per source and a 10 minute lock after 10
// consecutive failures.
type Limiter struct {
	mu      sync.Mutex
	entries map[string]*window
}

type window struct {
	minuteStart time.Time
	attempts    int
	failures    int
	consecutive int
	lockedUntil time.Time
}

// NewLimiter returns an empty limiter.
func NewLimiter() *Limiter { return &Limiter{entries: map[string]*window{}} }

func (l *Limiter) entry(key string, now time.Time) *window {
	current := l.entries[key]
	if current == nil {
		current = &window{minuteStart: now}
		l.entries[key] = current
	}
	if now.Sub(current.minuteStart) >= time.Minute {
		current.minuteStart = now
		current.attempts = 0
		current.failures = 0
	}
	return current
}

// BeginAttempt counts a pairing-code attempt. It returns false with a retry
// delay when the minute budget or the lock window is exhausted.
func (l *Limiter) BeginAttempt(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	current := l.entry(key, now)
	if now.Before(current.lockedUntil) {
		return false, current.lockedUntil.Sub(now)
	}
	if current.attempts >= 5 {
		return false, current.minuteStart.Add(time.Minute).Sub(now)
	}
	current.attempts++
	return true, 0
}

// Blocked reports whether failures have exhausted the budget. It does not
// count an attempt, so successful authenticated traffic is never throttled.
func (l *Limiter) Blocked(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	current := l.entry(key, now)
	if now.Before(current.lockedUntil) {
		return true, current.lockedUntil.Sub(now)
	}
	if current.failures >= 5 {
		return true, current.minuteStart.Add(time.Minute).Sub(now)
	}
	return false, 0
}

// Fail records an authentication failure.
func (l *Limiter) Fail(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	current := l.entry(key, now)
	current.failures++
	current.consecutive++
	if current.consecutive >= 10 {
		current.lockedUntil = now.Add(10 * time.Minute)
		current.consecutive = 0
	}
}

// Succeed resets the consecutive failure count.
func (l *Limiter) Succeed(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if current := l.entries[key]; current != nil {
		current.consecutive = 0
	}
}
