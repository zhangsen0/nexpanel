package events

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"
)

func recv(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("channel closed while waiting for event")
		}
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event")
		return Event{}
	}
}

func TestPublishSubscribeFilter(t *testing.T) {
	b := New()
	defer b.Close()
	ch, cancel := b.Subscribe("job", "audit")
	defer cancel()

	b.Publish("other", 1)
	b.Publish("job", map[string]any{"progress": 50})
	b.Publish("audit", json.RawMessage(`{"ok":true}`))

	ev1 := recv(t, ch)
	if ev1.Topic != "job" {
		t.Fatalf("topic = %q", ev1.Topic)
	}
	if ev1.ID == "" || ev1.Timestamp.IsZero() {
		t.Fatalf("missing id/timestamp: %+v", ev1)
	}
	var p map[string]any
	if err := json.Unmarshal(ev1.Payload, &p); err != nil || p["progress"] != float64(50) {
		t.Fatalf("payload = %s, %v", ev1.Payload, err)
	}
	ev2 := recv(t, ch)
	if ev2.Topic != "audit" || string(ev2.Payload) != `{"ok":true}` {
		t.Fatalf("second event = %+v", ev2)
	}
	if ev1.ID == ev2.ID {
		t.Fatalf("event IDs must be unique: %q", ev1.ID)
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected event %+v", ev)
	default:
	}
}

func TestSubscribeAllTopics(t *testing.T) {
	b := New()
	defer b.Close()
	ch, cancel := b.Subscribe()
	defer cancel()
	b.Publish("a", "x")
	b.Publish("b", "y")
	if e := recv(t, ch); e.Topic != "a" || string(e.Payload) != `"x"` {
		t.Fatalf("event = %+v", e)
	}
	if e := recv(t, ch); e.Topic != "b" || string(e.Payload) != `"y"` {
		t.Fatalf("event = %+v", e)
	}
}

func TestUnsubscribeClosesChannel(t *testing.T) {
	b := New()
	ch, cancel := b.Subscribe()
	cancel()
	if _, ok := <-ch; ok {
		t.Fatal("channel should be closed after cancel")
	}
	// Double cancel must not panic.
	cancel()
	b.Publish("x", 1)
	// Subscribing after cancel is independent.
	ch2, cancel2 := b.Subscribe("x")
	defer cancel2()
	b.Publish("x", 2)
	if e := recv(t, ch2); e.Topic != "x" {
		t.Fatalf("event = %+v", e)
	}
}

func TestSlowSubscriberDroppedWithoutBlocking(t *testing.T) {
	b := New()
	defer b.Close()
	slow, cancel := b.Subscribe()
	defer cancel()

	start := time.Now()
	for i := 0; i < SubscriberBuffer*4; i++ {
		b.Publish("flood", i)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("publishing blocked on slow subscriber: %v", elapsed)
	}
	// The slow subscriber is dropped: its channel is closed after the
	// buffered events are drained.
	drained := 0
	for range slow {
		drained++
	}
	if drained > SubscriberBuffer {
		t.Fatalf("received %d events, buffer is %d", drained, SubscriberBuffer)
	}

	// New subscribers still work.
	ch, cancel2 := b.Subscribe("after")
	defer cancel2()
	b.Publish("after", true)
	if e := recv(t, ch); e.Topic != "after" {
		t.Fatalf("event = %+v", e)
	}
}

func TestPublishAfterCloseIsNoop(t *testing.T) {
	b := New()
	ch, _ := b.Subscribe()
	b.Close()
	if _, ok := <-ch; ok {
		t.Fatal("channel should be closed by Close")
	}
	b.Publish("x", 1)
	b.Close()
	ch2, cancel := b.Subscribe("x")
	defer cancel()
	if _, ok := <-ch2; ok {
		t.Fatal("Subscribe after Close should return closed channel")
	}
}

func TestPublishUnencodablePayload(t *testing.T) {
	b := New()
	defer b.Close()
	ch, cancel := b.Subscribe()
	defer cancel()
	b.Publish("bad", make(chan int))
	if e := recv(t, ch); string(e.Payload) != "null" {
		t.Fatalf("payload = %s, want null", e.Payload)
	}
	b.Publish("nil", nil)
	if e := recv(t, ch); string(e.Payload) != "null" {
		t.Fatalf("payload = %s, want null", e.Payload)
	}
}

func TestConcurrentPublishSubscribe(t *testing.T) {
	b := New()
	defer b.Close()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				b.Publish(fmt.Sprintf("t%d", i%2), i*100+j)
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				ch, cancel := b.Subscribe("t0")
				select {
				case <-ch:
				case <-time.After(10 * time.Millisecond):
				}
				cancel()
			}
		}()
	}
	wg.Wait()
}
