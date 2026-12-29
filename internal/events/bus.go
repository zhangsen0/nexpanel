// Package events implements a small in-process publish/subscribe event bus.
// It is used for job progress, audit and SSE event delivery.
//
// Each subscriber has a bounded buffer. A publisher never blocks on a slow
// subscriber: when the buffer is full the subscriber is dropped and its
// channel is closed.
package events

import (
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// SubscriberBuffer is the capacity of each subscriber channel.
const SubscriberBuffer = 64

// Event is one published event. Payload is always valid JSON.
type Event struct {
	ID        string          `json:"id"`
	Topic     string          `json:"topic"`
	Timestamp time.Time       `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

type subscriber struct {
	ch     chan Event
	topics map[string]struct{} // nil means all topics
	id     uint64
}

// Bus is an in-process event broker safe for concurrent use.
type Bus struct {
	mu      sync.Mutex
	subs    map[uint64]*subscriber
	nextSub uint64
	nextID  atomic.Uint64
	closed  bool
}

// New creates an empty event bus.
func New() *Bus {
	return &Bus{subs: make(map[uint64]*subscriber)}
}

// Publish delivers payload to every subscriber of topic. Publish never blocks
// on a subscriber: slow subscribers whose buffer is full are dropped. Payload
// is JSON-encoded; values that cannot be encoded are published as null.
// Publishing on a closed bus is a no-op.
func (b *Bus) Publish(topic string, payload any) {
	raw, err := encodePayload(payload)
	if err != nil {
		raw = json.RawMessage("null")
	}
	ev := Event{
		ID:        "evt-" + strconv.FormatUint(b.nextID.Add(1), 10),
		Topic:     topic,
		Timestamp: time.Now().UTC(),
		Payload:   raw,
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	for id, sub := range b.subs {
		if sub.topics != nil {
			if _, ok := sub.topics[topic]; !ok {
				continue
			}
		}
		select {
		case sub.ch <- ev:
		default:
			// Slow subscriber: drop it instead of blocking the publisher.
			close(sub.ch)
			delete(b.subs, id)
		}
	}
}

// Subscribe returns a channel of events for the given topics and an
// unsubscribe function. With no topics the subscriber receives every event.
// The returned channel is closed by the unsubscribe function, by Close, or
// when the subscriber is dropped for being too slow.
func (b *Bus) Subscribe(topics ...string) (<-chan Event, func()) {
	ch := make(chan Event, SubscriberBuffer)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	b.nextSub++
	id := b.nextSub
	var filter map[string]struct{}
	if len(topics) > 0 {
		filter = make(map[string]struct{}, len(topics))
		for _, t := range topics {
			if t != "" {
				filter[t] = struct{}{}
			}
		}
		if len(filter) == 0 {
			filter = nil
		}
	}
	b.subs[id] = &subscriber{ch: ch, topics: filter, id: id}
	b.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mu.Lock()
			if sub, ok := b.subs[id]; ok {
				delete(b.subs, id)
				close(sub.ch)
			}
			b.mu.Unlock()
		})
	}
	return ch, unsubscribe
}

// Close closes all subscriber channels and makes future Publish calls no-ops.
// It is safe to call multiple times.
func (b *Bus) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	for id, sub := range b.subs {
		close(sub.ch)
		delete(b.subs, id)
	}
	b.mu.Unlock()
}

func encodePayload(payload any) (json.RawMessage, error) {
	switch p := payload.(type) {
	case nil:
		return json.RawMessage("null"), nil
	case json.RawMessage:
		if len(p) == 0 {
			return json.RawMessage("null"), nil
		}
		if !json.Valid(p) {
			return nil, errors.New("events: invalid json payload")
		}
		return append(json.RawMessage(nil), p...), nil
	default:
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		return raw, nil
	}
}
