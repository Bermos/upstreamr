// Package bus is an in-process publish/subscribe hub. The dashboard SSE
// stream, long-polling MCP calls and workers use it to react quickly. It is
// only an accelerator: every consumer also works from the store.
package bus

import (
	"sync"
	"time"
)

// Event is a notification that something changed.
type Event struct {
	Topic       string    `json:"topic"` // item, action, work, sync, approval, settings
	WorkspaceID string    `json:"workspace_id"`
	ID          string    `json:"id,omitempty"`
	AgentID     string    `json:"agent_id,omitempty"`
	At          time.Time `json:"at"`
}

// Bus fans events out to subscribers.
type Bus struct {
	mu   sync.Mutex
	subs map[int]chan Event
	next int
}

// New returns an empty bus.
func New() *Bus { return &Bus{subs: map[int]chan Event{}} }

// Publish sends an event to every subscriber without blocking.
func (b *Bus) Publish(e Event) {
	if b == nil {
		return
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, ch := range b.subs {
		select {
		case ch <- e:
		default: // slow subscriber: drop, it resyncs from the store
		}
	}
}

// Subscribe returns a channel of events and a cancel function.
func (b *Bus) Subscribe() (<-chan Event, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := b.next
	b.next++
	ch := make(chan Event, 64)
	b.subs[id] = ch
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if c, ok := b.subs[id]; ok {
			delete(b.subs, id)
			close(c)
		}
	}
}
