// Package throttle limits how often one caller may ask for something.
//
// The appview has two endpoints worth one: minting a game token, which costs an actor and a
// socket, and the public queries, which fold the whole receipt table on every request. Both
// were open to anyone with a loop; this is the cheapest honest brake.
//
// It is a token bucket per key, not a strict window: a player reloading the page twice must
// not be punished for it, while a script gets a handful of requests and then waits.
package throttle

import (
	"sync"
	"time"
)

// Limiter hands out tokens at `rate` per second, keeping at most `burst` for one key.
type Limiter struct {
	rate  float64
	burst float64
	now   func() time.Time

	mu     sync.Mutex
	bucket map[string]*state
	swept  time.Time
}

type state struct {
	tokens float64
	last   time.Time
}

// New builds a limiter allowing `perMinute` requests with a burst of `burst`.
func New(perMinute, burst int) *Limiter {
	return &Limiter{
		rate:   float64(perMinute) / 60.0,
		burst:  float64(burst),
		now:    time.Now,
		bucket: make(map[string]*state),
	}
}

// Allow spends one token for key, reporting whether it had one and, if not, how long until the
// next is available. An empty key gets no allowance: an unidentifiable caller is not a reason
// to stop counting.
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	l.sweep(now)
	b, ok := l.bucket[key]
	if !ok {
		b = &state{tokens: l.burst, last: now}
		l.bucket[key] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens < 1 {
		wait := time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
		if wait < time.Second {
			wait = time.Second
		}
		return false, wait
	}
	b.tokens--
	return true, 0
}

// sweep forgets buckets that have refilled, so a stream of one-shot callers cannot grow the
// map without bound. It runs at most once a minute.
func (l *Limiter) sweep(now time.Time) {
	if now.Sub(l.swept) < time.Minute {
		return
	}
	l.swept = now
	for key, b := range l.bucket {
		if now.Sub(b.last) > 10*time.Minute {
			delete(l.bucket, key)
		}
	}
}

// Clock replaces the time source; tests use it to skip the waiting.
func (l *Limiter) Clock(now func() time.Time) { l.now = now }
