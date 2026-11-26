package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/Namanjs/breaker/internal/mcp"
)

type SSEBroker struct {
	mu          sync.Mutex
	subscribers map[chan mcp.Event]struct{}
	closed      bool
}

func NewSSEBroker() *SSEBroker {
	return &SSEBroker{subscribers: make(map[chan mcp.Event]struct{})}
}

func (b *SSEBroker) Subscribe() (<-chan mcp.Event, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch := make(chan mcp.Event, 32)
	if b.closed {
		close(ch)
		return ch, func() {}
	}
	b.subscribers[ch] = struct{}{}
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.subscribers[ch]; ok {
			delete(b.subscribers, ch)
			close(ch)
		}
	}
}

func (b *SSEBroker) Publish(event mcp.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subscribers {
		select {
		case ch <- event:
		default:
		}
	}
}

func (b *SSEBroker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	for ch := range b.subscribers {
		close(ch)
		delete(b.subscribers, ch)
	}
}

func (b *SSEBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, ok := w.(http.Flusher)
	if !ok {
		fail(w, http.StatusInternalServerError, "streaming unavailable")
		return
	}
	stream, unsubscribe := b.Subscribe()
	defer unsubscribe()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	write := func(frame string) bool {
		_ = controller.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := fmt.Fprint(w, frame); err != nil {
			return false
		}
		err := controller.Flush()
		_ = controller.SetWriteDeadline(time.Time{})
		return err == nil
	}
	if !write(": connected\n\n") {
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if !write(": keepalive\n\n") {
				return
			}
		case event, ok := <-stream:
			if !ok {
				return
			}
			data, err := json.Marshal(event)
			if err == nil && !write(fmt.Sprintf("event: %s\ndata: %s\n\n", event.Type, data)) {
				return
			}
		}
	}
}
