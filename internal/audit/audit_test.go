package audit

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/events"
	"github.com/zhangsen0/nexpanel/internal/logging"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

func newStore(t *testing.T) *storage.Store {
	t.Helper()
	st, err := storage.Open(t.TempDir(), storage.Options{})
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newLogger(t *testing.T) *logging.Logger {
	t.Helper()
	l, err := logging.Open(t.TempDir(), logging.Options{})
	if err != nil {
		t.Fatalf("logging.Open: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func TestRecordPersistsLogsPublishesAndRedacts(t *testing.T) {
	st := newStore(t)
	log := newLogger(t)
	bus := events.New()
	defer bus.Close()
	rec := NewRecorder(st, log, bus, 10)
	ch, cancel := bus.Subscribe(TopicAudit)
	defer cancel()

	fixed := time.Date(2026, 12, 29, 10, 0, 0, 123456789, time.UTC)
	approved := fixed.Add(-time.Minute)
	rec.Record(Event{
		Time:          fixed,
		RequestID:     "req-1",
		UserID:        "user-1",
		Role:          "Admin",
		PluginID:      "web.nginx-manager",
		PluginVersion: "1.2.3",
		Capability:    "system.service.control",
		Operation:     "reload",
		Params: map[string]any{
			"service":  "nginx",
			"password": "pw-secret",
			"nested":   map[string]any{"token": "tok-secret", "name": "n"},
		},
		Target:     "nginx.service",
		Adapter:    "linux",
		Result:     "success",
		ErrorCode:  "",
		SystemCode: 0,
		DurationMS: 42,
		Confirmed:  true,
		ApprovedBy: "owner-1",
		ApprovedAt: &approved,
	})

	eventsList, err := rec.List(10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(eventsList) != 1 {
		t.Fatalf("List len = %d", len(eventsList))
	}
	ev := eventsList[0]
	if ev.EventID == "" || !strings.HasPrefix(ev.EventID, "audit-") {
		t.Fatalf("event id = %q", ev.EventID)
	}
	if !ev.Time.Equal(fixed) || ev.RequestID != "req-1" || ev.UserID != "user-1" || ev.Role != "Admin" ||
		ev.PluginID != "web.nginx-manager" || ev.PluginVersion != "1.2.3" ||
		ev.Capability != "system.service.control" || ev.Operation != "reload" ||
		ev.Target != "nginx.service" || ev.Adapter != "linux" || ev.Result != "success" ||
		ev.DurationMS != 42 || !ev.Confirmed || ev.ApprovedBy != "owner-1" ||
		ev.ApprovedAt == nil || !ev.ApprovedAt.Equal(approved) {
		t.Fatalf("stored event = %+v", ev)
	}
	params, ok := ev.Params.(map[string]any)
	if !ok {
		t.Fatalf("params type = %T", ev.Params)
	}
	if params["service"] != "nginx" || params["password"] != logging.RedactedValue {
		t.Fatalf("params = %#v", params)
	}
	nested := params["nested"].(map[string]any)
	if nested["token"] != logging.RedactedValue || nested["name"] != "n" {
		t.Fatalf("nested = %#v", nested)
	}

	// Persisted storage must not contain secrets either.
	items, err := st.List(Namespace, "")
	if err != nil || len(items) != 1 {
		t.Fatalf("storage items = %d, %v", len(items), err)
	}
	if strings.Contains(string(items[0].Value), "pw-secret") || strings.Contains(string(items[0].Value), "tok-secret") {
		t.Fatalf("secret persisted in storage: %s", items[0].Value)
	}
	if strings.Contains(items[0].Key, "pw-secret") {
		t.Fatal("secret persisted in key")
	}

	// Event bus publication.
	select {
	case busEv := <-ch:
		if busEv.Topic != TopicAudit || busEv.ID == "" || busEv.Timestamp.IsZero() {
			t.Fatalf("bus event = %+v", busEv)
		}
		var decoded Event
		if err := json.Unmarshal(busEv.Payload, &decoded); err != nil {
			t.Fatalf("bus payload: %v", err)
		}
		if decoded.EventID != ev.EventID {
			t.Fatalf("bus event id = %q, want %q", decoded.EventID, ev.EventID)
		}
		if strings.Contains(string(busEv.Payload), "pw-secret") || strings.Contains(string(busEv.Payload), "tok-secret") {
			t.Fatalf("secret published on bus: %s", busEv.Payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no audit event published")
	}

	// Structured log must contain the event but no secrets.
	logData, err := os.ReadFile(log.Path())
	if err != nil {
		t.Fatal(err)
	}
	ls := string(logData)
	if !strings.Contains(ls, ev.EventID) || !strings.Contains(ls, "system.service.control") {
		t.Fatalf("audit log missing event: %s", ls)
	}
	if strings.Contains(ls, "pw-secret") || strings.Contains(ls, "tok-secret") {
		t.Fatalf("secret leaked into log: %s", ls)
	}
}

func TestRetentionAndListOrder(t *testing.T) {
	st := newStore(t)
	rec := NewRecorder(st, nil, nil, 3)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		rec.Record(Event{
			Time:    base.Add(time.Duration(i) * time.Second),
			EventID: "e" + string(rune('0'+i)),
			Params:  map[string]any{"n": i},
		})
	}
	list, err := rec.List(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("retained = %d, want 3", len(list))
	}
	for i, want := range []string{"e4", "e3", "e2"} {
		if list[i].EventID != want {
			t.Fatalf("list[%d] = %q, want %s", i, list[i].EventID, want)
		}
	}
	items, err := st.List(Namespace, "")
	if err != nil || len(items) != 3 {
		t.Fatalf("storage retained = %d, %v", len(items), err)
	}
	limited, err := rec.List(2)
	if err != nil || len(limited) != 2 || limited[0].EventID != "e4" {
		t.Fatalf("List(2) = %+v, %v", limited, err)
	}
	// A new recorder on the same store sees persisted events.
	rec2 := NewRecorder(st, nil, nil, 3)
	again, err := rec2.List(10)
	if err != nil || len(again) != 3 {
		t.Fatalf("new recorder List = %d, %v", len(again), err)
	}
}

func TestRecordFillsTimeAndGeneratedID(t *testing.T) {
	st := newStore(t)
	rec := NewRecorder(st, nil, nil, 0)
	before := time.Now().UTC().Add(-time.Second)
	rec.Record(Event{Operation: "op"})
	list, err := rec.List(1)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v", list, err)
	}
	if list[0].EventID == "" || !strings.HasPrefix(list[0].EventID, "audit-") {
		t.Fatalf("generated id = %q", list[0].EventID)
	}
	if list[0].Time.Before(before) || list[0].Time.Location() != time.UTC {
		t.Fatalf("time = %v", list[0].Time)
	}
	rec.Record(Event{Operation: "op2"})
	list2, _ := rec.List(2)
	if list2[0].EventID == list2[1].EventID {
		t.Fatal("generated event IDs are not unique")
	}
}

func TestConcurrentRecords(t *testing.T) {
	st := newStore(t)
	rec := NewRecorder(st, nil, nil, 25)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec.Record(Event{
				Operation: "concurrent",
				Params:    map[string]any{"i": i, "token": "secret"},
			})
		}(i)
	}
	wg.Wait()
	list, err := rec.List(100)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 25 {
		t.Fatalf("retained = %d, want 25", len(list))
	}
	for _, ev := range list {
		params := ev.Params.(map[string]any)
		if params["token"] != logging.RedactedValue {
			t.Fatalf("token not redacted: %#v", params)
		}
	}
	if _, err := rec.List(0); err != nil {
		t.Fatal(err)
	}
}

func TestStartTimeIsIndexedByTime(t *testing.T) {
	st := newStore(t)
	rec := NewRecorder(st, nil, nil, 10)
	rec.Record(Event{Time: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), EventID: "later"})
	rec.Record(Event{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), EventID: "earlier"})
	list, err := rec.List(10)
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %v, %v", list, err)
	}
	if list[0].EventID != "later" || list[1].EventID != "earlier" {
		t.Fatalf("order = %+v", list)
	}
}

func TestRecordFailureIsLoggedNotPanicked(t *testing.T) {
	dir := t.TempDir()
	st, err := storage.Open(dir, storage.Options{})
	if err != nil {
		t.Fatal(err)
	}
	log := newLogger(t)
	rec := NewRecorder(st, log, nil, 10)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	rec.Record(Event{Operation: "will-fail"})
	data, err := os.ReadFile(log.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "audit load failed") {
		t.Fatalf("failure not logged: %s", data)
	}
	if _, err := rec.List(10); err == nil {
		t.Fatal("List on closed store should fail")
	}
}

func TestReadOnlyStoreRecordDoesNotPersist(t *testing.T) {
	dir := t.TempDir()
	st, err := storage.Open(dir, storage.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := storage.Open(dir, storage.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	log := newLogger(t)
	rec := NewRecorder(ro, log, nil, 10)
	rec.Record(Event{Operation: "readonly"})
	data, _ := os.ReadFile(log.Path())
	if !strings.Contains(string(data), "audit record failed") {
		t.Fatalf("write failure not logged: %s", data)
	}
	list, err := rec.List(10)
	if err != nil || len(list) != 0 {
		t.Fatalf("List on read-only store = %v, %v", list, err)
	}
}

func TestNilRecorderAndNilStore(t *testing.T) {
	var rec *Recorder
	rec.Record(Event{})
	if _, err := rec.List(1); err == nil {
		t.Fatal("nil recorder List should fail")
	}
	bad := NewRecorder(nil, nil, nil, 1)
	bad.Record(Event{Operation: "no-store"})
	_, err := bad.List(1)
	var e *errs.Error
	if !errors.As(err, &e) {
		t.Fatalf("nil store List error = %v", err)
	}
}
