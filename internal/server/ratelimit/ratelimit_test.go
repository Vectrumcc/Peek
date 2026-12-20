package ratelimit

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLimiterConcurrentBurst(t *testing.T) {
	l := New(10, time.Minute)
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.Reserve("1.2.3.4") {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 10 {
		t.Fatalf("%d reservations passed, want exactly 10", ok.Load())
	}
}

func TestLimiterRelease(t *testing.T) {
	l := New(1, time.Minute)
	if !l.Reserve("k") || l.Reserve("k") {
		t.Fatal("limit of 1 not enforced")
	}
	l.Release("k")
	if !l.Reserve("k") {
		t.Fatal("released slot not reusable")
	}
}

func TestLimiterSweeps(t *testing.T) {
	l := New(5, time.Minute)
	old := time.Now().Add(-2 * time.Minute)
	for i := range 100 {
		l.hits[string(rune('a'+i%26))+string(rune('a'+i/26))] = []time.Time{old}
	}
	l.lastSweep = old
	l.Reserve("fresh")
	l.mu.Lock()
	n := len(l.hits)
	l.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d keys after sweep, want only the fresh one", n)
	}
}
