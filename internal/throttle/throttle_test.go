package throttle

import (
	"testing"
	"time"
)

func clock(t *testing.T) (*Limiter, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	l := New(60, 3) // one a second, three at once
	l.Clock(func() time.Time { return now })
	return l, &now
}

func TestABurstIsAllowedThenTheTapStops(t *testing.T) {
	l, _ := clock(t)
	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow("a"); !ok {
			t.Fatalf("request %d inside the burst was refused", i)
		}
	}
	ok, wait := l.Allow("a")
	if ok {
		t.Fatal("a fourth request with a burst of three was allowed")
	}
	if wait <= 0 || wait > time.Second {
		t.Fatalf("wait %v, want about a second", wait)
	}
}

func TestTheBucketRefillsOverTime(t *testing.T) {
	l, now := clock(t)
	for i := 0; i < 4; i++ {
		l.Allow("a")
	}
	*now = now.Add(time.Second)
	if ok, _ := l.Allow("a"); !ok {
		t.Fatal("a second later the bucket should have one token")
	}
	if ok, _ := l.Allow("a"); ok {
		t.Fatal("two requests in the same second must not both pass")
	}
}

func TestCallersAreCountedApart(t *testing.T) {
	l, _ := clock(t)
	for i := 0; i < 3; i++ {
		l.Allow("a")
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Fatal("one caller exhausted another's allowance")
	}
}

func TestIdleBucketsAreForgotten(t *testing.T) {
	l, now := clock(t)
	l.Allow("a")
	*now = now.Add(11 * time.Minute)
	l.Allow("b") // sweeps
	l.mu.Lock()
	_, kept := l.bucket["a"]
	l.mu.Unlock()
	if kept {
		t.Error("a bucket idle for eleven minutes was kept")
	}
}

func TestNillimiterAllowsEverything(t *testing.T) {
	// A server with no limiter configured (tests, tools) must not panic.
	var l *Limiter
	if ok, _ := l.Allow("a"); !ok {
		t.Fatal("a nil limiter refused a request")
	}
}
