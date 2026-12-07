package api

import (
	"sync"
	"time"
)

const (
	// annotationBurst is how many annotation writes a share link can make at once.
	annotationBurst = 20
	// annotationRefill is the time between new tokens after the burst is spent.
	// 20 up front, then one per second, per API process.
	annotationRefill = time.Second
)

// annLimiter is a token bucket keyed by share id.
type annLimiter struct {
	mu     sync.Mutex
	burst  float64
	refill time.Duration
	hits   map[string]*annBucket
}

type annBucket struct {
	tokens float64
	at     time.Time
}

func newAnnLimiter(burst int, refill time.Duration) *annLimiter {
	if burst < 1 {
		burst = 1
	}
	if refill <= 0 {
		refill = time.Second
	}
	return &annLimiter{
		burst:  float64(burst),
		refill: refill,
		hits:   map[string]*annBucket{},
	}
}

func (l *annLimiter) allow(id string, now time.Time) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.hits) > 1000 {
		for k, b := range l.hits {
			if now.Sub(b.at) > 10*time.Minute {
				delete(l.hits, k)
			}
		}
	}
	b := l.hits[id]
	if b == nil {
		b = &annBucket{tokens: l.burst, at: now}
		l.hits[id] = b
	}
	if elapsed := now.Sub(b.at); elapsed > 0 {
		b.tokens += elapsed.Seconds() * (float64(time.Second) / float64(l.refill))
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.at = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
