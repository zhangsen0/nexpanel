// Package audit records security-relevant system events.
//
// Audit events are persisted in the storage namespace "core.audit" with keys
// ordered by time and event id, written to the structured log, and published
// on the event bus topic "audit". Sensitive parameter fields are redacted
// before persistence, logging or publication.
package audit

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/events"
	"github.com/zhangsen0/nexpanel/internal/logging"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

const (
	// Namespace is the storage namespace used for audit persistence.
	Namespace = "core.audit"
	// TopicAudit is the event bus topic published for every audit event.
	TopicAudit = "audit"
	// DefaultMax is the default retention count for audit events.
	DefaultMax = 10000
)

// Event is one audit record. It contains every field required by architecture
// section 10.4.
type Event struct {
	Time          time.Time  `json:"time"`
	EventID       string     `json:"event_id"`
	RequestID     string     `json:"request_id,omitempty"`
	UserID        string     `json:"user_id,omitempty"`
	Role          string     `json:"role,omitempty"`
	PluginID      string     `json:"plugin_id,omitempty"`
	PluginVersion string     `json:"plugin_version,omitempty"`
	Capability    string     `json:"capability,omitempty"`
	Operation     string     `json:"operation,omitempty"`
	Params        any        `json:"params,omitempty"`
	Target        string     `json:"target,omitempty"`
	Adapter       string     `json:"adapter,omitempty"`
	Result        string     `json:"result,omitempty"`
	ErrorCode     string     `json:"error_code,omitempty"`
	SystemCode    any        `json:"system_code,omitempty"`
	DurationMS    int64      `json:"duration_ms"`
	Confirmed     bool       `json:"confirmed"`
	ApprovedBy    string     `json:"approved_by,omitempty"`
	ApprovedAt    *time.Time `json:"approved_at,omitempty"`
}

// Recorder persists, logs and publishes audit events. It is safe for
// concurrent use.
type Recorder struct {
	st  *storage.Store
	log *logging.Logger
	bus *events.Bus
	max int

	mu      sync.Mutex
	keys    []string
	loaded  bool
	loadErr error
	seq     atomic.Uint64
}

// NewRecorder creates a recorder. max bounds how many audit events are
// retained; values <= 0 use DefaultMax.
func NewRecorder(st *storage.Store, log *logging.Logger, bus *events.Bus, max int) *Recorder {
	if max <= 0 {
		max = DefaultMax
	}
	return &Recorder{st: st, log: log, bus: bus, max: max}
}

// Record persists an audit event, logs it, and publishes it on the bus. It
// fills Time and EventID when omitted and redacts sensitive parameter fields.
// Errors are reported through the logger because Record has no return value.
func (r *Recorder) Record(ev Event) {
	if r == nil {
		return
	}
	if ev.Time.IsZero() {
		ev.Time = time.Now().UTC()
	} else {
		ev.Time = ev.Time.UTC()
	}
	if ev.EventID == "" {
		ev.EventID = r.newEventID()
	}
	if ev.Params != nil {
		ev.Params = logging.RedactAny(ev.Params)
	}
	if ev.SystemCode != nil {
		ev.SystemCode = logging.RedactAny(ev.SystemCode)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.loadLocked(); err != nil {
		r.logError("audit load failed", "error", err, "event_id", ev.EventID)
		return
	}
	key := auditKey(ev.Time, ev.EventID)
	if err := r.st.Put(Namespace, key, ev); err != nil {
		r.logError("audit record failed", "error", err, "event_id", ev.EventID)
		return
	}
	r.insertKeyLocked(key)

	// Trim oldest records beyond the retention bound.
	if len(r.keys) > r.max {
		remove := len(r.keys) - r.max
		for _, old := range r.keys[:remove] {
			if err := r.st.Delete(Namespace, old); err != nil {
				r.logError("audit retention failed", "error", err, "key", old)
			}
		}
		r.keys = append([]string(nil), r.keys[remove:]...)
	}

	r.logRecord(ev)
	if r.bus != nil {
		r.bus.Publish(TopicAudit, ev)
	}
}

// List returns up to limit audit events, newest first. A limit <= 0 uses 100;
// limits above 1000 are clamped.
func (r *Recorder) List(limit int) ([]Event, error) {
	if r == nil {
		return nil, errs.New(errs.Internal, "审计记录器不可用")
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.loadLocked(); err != nil {
		return nil, err
	}
	if r.st == nil {
		return nil, errs.New(errs.Internal, "存储不可用")
	}
	out := make([]Event, 0, min(limit, len(r.keys)))
	for i := len(r.keys) - 1; i >= 0 && len(out) < limit; i-- {
		raw, ok, err := r.st.Get(Namespace, r.keys[i])
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		var ev Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			return nil, fmt.Errorf("audit: decode %q: %w", r.keys[i], err)
		}
		out = append(out, ev)
	}
	return out, nil
}

func (r *Recorder) loadLocked() error {
	if r.loaded {
		return r.loadErr
	}
	if r.st == nil {
		r.loadErr = errs.New(errs.Internal, "存储不可用")
		return r.loadErr
	}
	items, err := r.st.List(Namespace, "")
	if err != nil {
		r.loadErr = err
		return err
	}
	r.keys = r.keys[:0]
	for _, it := range items {
		r.keys = append(r.keys, it.Key)
	}
	sort.Strings(r.keys)
	r.loaded = true
	r.loadErr = nil
	return nil
}

func (r *Recorder) insertKeyLocked(key string) {
	i := sort.SearchStrings(r.keys, key)
	if i < len(r.keys) && r.keys[i] == key {
		return
	}
	r.keys = append(r.keys, "")
	copy(r.keys[i+1:], r.keys[i:])
	r.keys[i] = key
}

func (r *Recorder) logRecord(ev Event) {
	if r.log == nil {
		return
	}
	r.log.Info("audit",
		"event_id", ev.EventID,
		"event_time", ev.Time,
		"request_id", ev.RequestID,
		"user_id", ev.UserID,
		"role", ev.Role,
		"plugin_id", ev.PluginID,
		"plugin_version", ev.PluginVersion,
		"capability", ev.Capability,
		"operation", ev.Operation,
		"params", ev.Params,
		"target", ev.Target,
		"adapter", ev.Adapter,
		"result", ev.Result,
		"error_code", ev.ErrorCode,
		"system_code", ev.SystemCode,
		"duration_ms", ev.DurationMS,
		"confirmed", ev.Confirmed,
		"approved_by", ev.ApprovedBy,
		"approved_at", ev.ApprovedAt,
	)
}

func (r *Recorder) logError(msg string, args ...any) {
	if r.log != nil {
		r.log.Error(msg, args...)
	}
}

func (r *Recorder) newEventID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "audit-" + hex.EncodeToString(b[:])
	}
	return "audit-" + strconv.FormatInt(time.Now().UnixNano(), 10) + "-" +
		strconv.FormatUint(r.seq.Add(1), 10)
}

func auditKey(t time.Time, id string) string {
	return t.UTC().Format("20060102T150405.000000000Z") + "/" + id
}
