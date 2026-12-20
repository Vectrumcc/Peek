// Package ratelimit is a small per-key sliding-window limiter.
package ratelimit

import (
	"sync"
	"time"
)

// Limiter allows at most max reservations per key within window.
type Limiter struct {
	max    int
	window time.Duration

	mu        sync.Mutex
	hits      map[string][]time.Time
	lastSweep time.Time
}

func New(max int, window time.Duration) *Limiter {
	return &Limiter{max: max, window: window, hits: map[string][]time.Time{}, lastSweep: time.Now()}
}

func (l *Limiter) prune(key string, now time.Time) []time.Time {
	var keep []time.Time
	for _, t := range l.hits[key] {
		if now.Sub(t) < l.window {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(l.hits, key)
	} else {
		l.hits[key] = keep
	}
	return keep
}

// sweep drops every idle key, at most once per window, so keys that never
// come back do not accumulate.
func (l *Limiter) sweep(now time.Time) {
	if now.Sub(l.lastSweep) < l.window {
		return
	}
	l.lastSweep = now
	for k := range l.hits {
		l.prune(k, now)
	}
}

// Reserve atomically checks the limit and, if there is room, records a hit.
// It reports whether the caller may proceed. Use Release to hand the slot
// back (for example after a successful login).
func (l *Limiter) Reserve(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.sweep(now)
	if len(l.prune(key, now)) >= l.max {
		return false
	}
	l.hits[key] = append(l.hits[key], now)
	return true
}

// Release removes the most recent hit of key.
func (l *Limiter) Release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.hits[key]
	if len(h) <= 1 {
		delete(l.hits, key)
		return
	}
	l.hits[key] = h[:len(h)-1]
}
