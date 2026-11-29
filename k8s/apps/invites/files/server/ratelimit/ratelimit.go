// Package ratelimit limits how often each key can do something.
package ratelimit

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Limiter holds one token bucket per key, for a bounded number of keys.
type Limiter struct {
	every   time.Duration
	burst   int
	maxKeys int
	now     func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	limiter *rate.Limiter
	used    time.Time
}

// New allows each key a burst of attempts, then one per interval.
func New(every time.Duration, burst, maxKeys int, now func() time.Time) *Limiter {
	return &Limiter{every: every, burst: burst, maxKeys: maxKeys, now: now, buckets: map[string]*bucket{}}
}

// Allow reports whether key can make another attempt now.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		l.dropRefilled(now)
		if len(l.buckets) >= l.maxKeys {
			return false
		}
		b = &bucket{limiter: rate.NewLimiter(rate.Every(l.every), l.burst)}
		l.buckets[key] = b
	}
	b.used = now
	return b.limiter.AllowN(now, 1)
}

// dropRefilled forgets buckets that are full again, which are no different
// from new ones.
func (l *Limiter) dropRefilled(now time.Time) {
	if len(l.buckets) < l.maxKeys {
		return
	}
	refill := l.every * time.Duration(l.burst)
	for key, b := range l.buckets {
		if now.Sub(b.used) >= refill {
			delete(l.buckets, key)
		}
	}
}
