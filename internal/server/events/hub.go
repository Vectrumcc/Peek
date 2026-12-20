// Package events fans out "state changed" notifications to connected devices.
package events

import (
	"slices"
	"sync"
)

type sub struct{ ch chan string }

// Hub holds per-device subscriptions. Notifications coalesce: each
// subscription has a one-slot buffer and sends never block.
type Hub struct {
	mu        sync.Mutex
	subs      map[string]map[*sub]struct{}
	listeners []func(deviceID string)
	done      chan struct{}
	closeOnce sync.Once
}

func New() *Hub { return &Hub{subs: map[string]map[*sub]struct{}{}, done: make(chan struct{})} }

// Done is closed by Close; long-lived streams end when it is.
func (h *Hub) Done() <-chan struct{} { return h.done }

// Close tells every open stream to end (server shutdown). Idempotent.
func (h *Hub) Close() { h.closeOnce.Do(func() { close(h.done) }) }

// Subscribe returns a channel receiving the device ID on each (coalesced)
// notification, and a function that cancels the subscription.
func (h *Hub) Subscribe(deviceID string) (<-chan string, func()) {
	s := &sub{ch: make(chan string, 1)}
	h.mu.Lock()
	if h.subs[deviceID] == nil {
		h.subs[deviceID] = map[*sub]struct{}{}
	}
	h.subs[deviceID][s] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	return s.ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs[deviceID], s)
			if len(h.subs[deviceID]) == 0 {
				delete(h.subs, deviceID)
			}
			h.mu.Unlock()
		})
	}
}

// Online reports whether the device has at least one active subscription.
func (h *Hub) Online(deviceID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[deviceID]) > 0
}

// OnNotify registers a listener called (in its own goroutine) on every
// Notify(deviceID), and with "" once per NotifyAll.
func (h *Hub) OnNotify(fn func(deviceID string)) {
	h.mu.Lock()
	h.listeners = append(h.listeners, fn)
	h.mu.Unlock()
}

func signal(s *sub, id string) {
	select {
	case s.ch <- id:
	default:
	}
}

// Notify wakes the subscriptions of one device.
func (h *Hub) Notify(deviceID string) {
	h.mu.Lock()
	for s := range h.subs[deviceID] {
		signal(s, deviceID)
	}
	ls := slices.Clone(h.listeners)
	h.mu.Unlock()
	for _, fn := range ls {
		go fn(deviceID)
	}
}

// NotifyAll wakes every subscription; listeners are called once with "".
func (h *Hub) NotifyAll() {
	h.mu.Lock()
	for id, set := range h.subs {
		for s := range set {
			signal(s, id)
		}
	}
	ls := slices.Clone(h.listeners)
	h.mu.Unlock()
	for _, fn := range ls {
		go fn("")
	}
}
