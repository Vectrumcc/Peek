package events

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestHubCoalesces(t *testing.T) {
	h := New()
	ch, cancel := h.Subscribe("d1")
	defer cancel()
	h.Notify("d1")
	h.Notify("d1")
	h.Notify("d1")
	n := 0
	for {
		select {
		case <-ch:
			n++
			continue
		default:
		}
		break
	}
	if n != 1 {
		t.Fatalf("received %d, want 1", n)
	}
}

func TestHubUnsubscribe(t *testing.T) {
	h := New()
	ch, cancel := h.Subscribe("d1")
	if !h.Online("d1") {
		t.Fatal("want online")
	}
	cancel()
	cancel() // idempotent
	if h.Online("d1") {
		t.Fatal("want offline")
	}
	h.Notify("d1")
	select {
	case <-ch:
		t.Fatal("received after unsubscribe")
	default:
	}
}

func TestHubIsolationAndNotifyAll(t *testing.T) {
	h := New()
	a, ca := h.Subscribe("a")
	b, cb := h.Subscribe("b")
	defer ca()
	defer cb()
	h.Notify("a")
	select {
	case <-b:
		t.Fatal("b woken by a")
	default:
	}
	<-a
	h.NotifyAll()
	for _, c := range []<-chan string{a, b} {
		select {
		case <-c:
		default:
			t.Fatal("NotifyAll missed a subscriber")
		}
	}
}

func TestHubListeners(t *testing.T) {
	h := New()
	var got atomic.Value
	done := make(chan struct{}, 2)
	h.OnNotify(func(id string) { got.Store(id); done <- struct{}{} })
	h.Notify("x")
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("listener not called")
	}
	if got.Load() != "x" {
		t.Fatalf("got %v", got.Load())
	}
	h.NotifyAll()
	<-done
	if got.Load() != "" {
		t.Fatalf("got %v", got.Load())
	}
}
