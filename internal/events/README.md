# internal/events

In-process publish/subscribe event bus used for job, audit and SSE events.
Standard library only.

## API

```go
New() *Bus
(*Bus) Publish(topic string, payload any)
(*Bus) Subscribe(topics ...string) (<-chan Event, func())
(*Bus) Close()
```

```go
type Event struct {
    ID        string          `json:"id"`
    Topic     string          `json:"topic"`
    Timestamp time.Time       `json:"timestamp"`
    Payload   json.RawMessage `json:"payload"`
}
```

## Behavior

* Each subscriber has a buffered channel of `SubscriberBuffer` (64) events.
* `Publish` never blocks: when a subscriber buffer is full, that subscriber is
  dropped and its channel closed. Slow consumers cannot stall publishers.
* `Subscribe()` with no topics receives every event; otherwise only the listed
  topics. The returned cancel function removes the subscriber and closes its
  channel (safe to call more than once).
* `Close` closes all subscriber channels and makes later `Publish` calls
  no-ops. `Subscribe` after `Close` returns a closed channel.
* Payloads are JSON-encoded; `json.RawMessage` is copied after validation, and
  unencodable values are published as `null`.
* Event IDs are unique per bus (`evt-<n>`) and timestamps are UTC.

Tests cover topic filtering, unsubscribe/close, slow-subscriber dropping,
unencodable payloads and concurrent publish/subscribe.
