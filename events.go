package main

import "sync"

// eventHub broadcasts lightweight board-change notifications to connected SSE clients.
type eventHub struct {
	mu      sync.Mutex
	clients map[chan struct{}]struct{}
}

func newEventHub() *eventHub {
	return &eventHub{clients: map[chan struct{}]struct{}{}}
}

func (h *eventHub) subscribe() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.clients, ch)
			h.mu.Unlock()
		})
	}
}

func (h *eventHub) notify() {
	if h == nil {
		return
	}
	h.mu.Lock()
	for ch := range h.clients {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	h.mu.Unlock()
}
