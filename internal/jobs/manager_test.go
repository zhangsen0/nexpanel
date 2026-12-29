package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/events"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

func testDirs(t *testing.T) (dataDir, jobsDir string) {
	t.Helper()
	root := t.TempDir()
	return filepath.Join(root, "data"), filepath.Join(root, "jobs")
}

func openStore(t *testing.T, dir string) *storage.Store {
	t.Helper()
	st, err := storage.Open(dir, storage.Options{})
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var e *errs.Error
	if !errors.As(err, &e) {
		t.Fatalf("error = %v, want code %s", err, code)
	}
	if e.Code != code {
		t.Fatalf("error code = %s, want %s (%v)", e.Code, code, err)
	}
}

func waitState(t *testing.T, m *Manager, id string, want State, timeout time.Duration) *Job {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last *Job
	for time.Now().Before(deadline) {
		job, err := m.Get(id)
		if err == nil {
			last = job
			if job.State == want {
				return job
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s did not reach %s; last=%+v", id, want, last)
	return nil
}

func TestSubmitRunProgressLogAndEvent(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	bus := events.New()
	defer bus.Close()
	m, err := NewManager(st, bus, Options{JobsDir: jobsDir})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()

	ch, cancel := bus.Subscribe(TopicJob)
	defer cancel()

	if err := m.Register("work", func(ctx context.Context, job *Job, rt Runtime) error {
		if string(job.Args) != `{"n":1}` {
			return fmt.Errorf("unexpected args %s", job.Args)
		}
		rt.Log("info", "step one")
		rt.Progress(30)
		rt.Log("warn", "step two")
		rt.Progress(80)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()

	job, err := m.Submit(Spec{
		PluginID:  "p1",
		UserID:    "user-1",
		Handler:   "work",
		Args:      json.RawMessage(`{"n":1}`),
		RequestID: "req-1",
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if job.ID == "" || job.LogRef != job.ID || job.State != StateQueued {
		t.Fatalf("submitted job = %+v", job)
	}
	if job.CreatedAt.IsZero() || job.CreatedAt.Location() != time.UTC {
		t.Fatalf("created_at = %v", job.CreatedAt)
	}

	done := waitState(t, m, job.ID, StateSucceeded, 3*time.Second)
	if done.Progress != 100 || done.ErrorCode != "" || done.RetryCount != 0 || done.RequestID != "req-1" || done.PluginID != "p1" {
		t.Fatalf("finished job = %+v", done)
	}
	if done.UserID != "user-1" {
		t.Fatalf("user_id = %q, want user-1", done.UserID)
	}
	if done.LogSize <= 0 {
		t.Fatalf("log size = %d", done.LogSize)
	}
	logs, err := m.Logs(job.ID, 0, 0)
	if err != nil {
		t.Fatalf("Logs: %v", err)
	}
	if !strings.Contains(string(logs), "step one") || !strings.Contains(string(logs), "step two") {
		t.Fatalf("logs = %q", logs)
	}
	if int64(len(logs)) != done.LogSize {
		t.Fatalf("log size %d != file bytes %d", done.LogSize, len(logs))
	}

	// The job file must be append-only and private.
	info, err := os.Stat(filepath.Join(jobsDir, job.ID+".log"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("log permissions = %o", info.Mode().Perm())
	}
	di, _ := os.Stat(jobsDir)
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("jobs dir permissions = %o", di.Mode().Perm())
	}

	// At least one job event was published.
	select {
	case ev := <-ch:
		if ev.Topic != TopicJob || ev.ID == "" || ev.Timestamp.IsZero() {
			t.Fatalf("event = %+v", ev)
		}
		var j Job
		if err := json.Unmarshal(ev.Payload, &j); err != nil || j.ID != job.ID {
			t.Fatalf("event payload = %s, %v", ev.Payload, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no job event received")
	}

	// Get/List snapshots.
	got, err := m.Get(job.ID)
	if err != nil || got.ID != job.ID {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	got.State = StateFailed // must not mutate internal state
	again, _ := m.Get(job.ID)
	if again.State != StateSucceeded {
		t.Fatal("Get returned internal pointer")
	}
	list, err := m.List(10)
	if err != nil || len(list) != 1 || list[0].ID != job.ID {
		t.Fatalf("List = %v, %v", list, err)
	}
	_, err = m.Get("missing")
	requireCode(t, err, errs.NotFound)
}

func TestCancelRunningAndQueued(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	if err := m.Register("block", func(ctx context.Context, job *Job, rt Runtime) error {
		rt.Log("info", "started")
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	running, err := m.Submit(Spec{PluginID: "p", Handler: "block"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, m, running.ID, StateRunning, 2*time.Second)
	if err := m.Cancel(running.ID); err != nil {
		t.Fatalf("Cancel running: %v", err)
	}
	done := waitState(t, m, running.ID, StateCancelled, 2*time.Second)
	if done.ErrorCode != errs.TaskCancelled {
		t.Fatalf("error code = %q", done.ErrorCode)
	}
	if err := m.Cancel(running.ID); err != nil {
		t.Fatalf("Cancel already cancelled: %v", err)
	}

	// Hold the per-plugin concurrency slot with a running job, then verify a
	// queued job can be cancelled before it starts.
	blocker, err := m.Submit(Spec{PluginID: "p", Handler: "block"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, m, blocker.ID, StateRunning, 2*time.Second)
	queued, err := m.Submit(Spec{PluginID: "p", Handler: "block"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Cancel(queued.ID); err != nil {
		t.Fatalf("Cancel queued: %v", err)
	}
	q, _ := m.Get(queued.ID)
	if q.State != StateCancelled || q.ErrorCode != errs.TaskCancelled {
		t.Fatalf("queued job = %+v", q)
	}
	if err := m.Cancel(blocker.ID); err != nil {
		t.Fatalf("Cancel blocker: %v", err)
	}
	waitState(t, m, blocker.ID, StateCancelled, 2*time.Second)
	// A finished job cannot be cancelled.
	if err := m.Cancel("missing"); err == nil {
		t.Fatal("Cancel missing should fail")
	} else {
		requireCode(t, err, errs.NotFound)
	}

	// Succeeded jobs reject cancellation with CONFLICT.
	if err := m.Register("ok", func(ctx context.Context, job *Job, rt Runtime) error { return nil }); err != nil {
		t.Fatal(err)
	}
	okJob, err := m.Submit(Spec{Handler: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, m, okJob.ID, StateSucceeded, 2*time.Second)
	requireCode(t, m.Cancel(okJob.ID), errs.Conflict)
}

func TestTimeout(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, DefaultTimeout: 60 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Register("slow", func(ctx context.Context, job *Job, rt Runtime) error {
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	job, err := m.Submit(Spec{Handler: "slow"})
	if err != nil {
		t.Fatal(err)
	}
	done := waitState(t, m, job.ID, StateFailed, 3*time.Second)
	if done.ErrorCode != errs.TaskTimeout {
		t.Fatalf("error code = %q, want TASK_TIMEOUT", done.ErrorCode)
	}
	if done.RetryCount != 0 {
		t.Fatalf("timeout must not be retried: retry=%d", done.RetryCount)
	}
}

func TestQueueFullAndLimits(t *testing.T) {
	if got := (Options{}).Resolve(); got.MaxQueue != DefaultMaxQueue || got.Workers != DefaultWorkers ||
		got.PerPlugin != DefaultPerPlugin || got.DefaultTimeout != DefaultTimeout || got.MaxRetries != DefaultMaxRetries {
		t.Fatalf("resolved defaults = %+v", got)
	}
	got := Options{MaxQueue: HardMaxQueue + 1, Workers: HardMaxWorkers + 1, PerPlugin: HardMaxPerPlugin + 1}.Resolve()
	if got.MaxQueue != HardMaxQueue || got.Workers != HardMaxWorkers || got.PerPlugin != HardMaxPerPlugin {
		t.Fatalf("hard limits not applied: %+v", got)
	}

	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, MaxQueue: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Register("h", func(ctx context.Context, job *Job, rt Runtime) error { return nil }); err != nil {
		t.Fatal(err)
	}
	// Workers are not started, so nothing drains the queue.
	var ids []string
	for i := 0; i < 2; i++ {
		job, err := m.Submit(Spec{Handler: "h"})
		if err != nil {
			t.Fatalf("Submit %d: %v", i, err)
		}
		ids = append(ids, job.ID)
	}
	_, err = m.Submit(Spec{Handler: "h"})
	requireCode(t, err, errs.Conflict)

	// Starting workers drains the queue and frees capacity.
	m.Start()
	for _, id := range ids {
		waitState(t, m, id, StateSucceeded, 2*time.Second)
	}
	if _, err := m.Submit(Spec{Handler: "h"}); err != nil {
		t.Fatalf("Submit after drain: %v", err)
	}
}

func TestRegistrationValidation(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	if err := m.Register("", func(ctx context.Context, job *Job, rt Runtime) error { return nil }); err == nil {
		t.Fatal("empty name accepted")
	}
	if err := m.Register("h", nil); err == nil {
		t.Fatal("nil handler accepted")
	}
	if err := m.Register("h", func(ctx context.Context, job *Job, rt Runtime) error { return nil }, " "); err == nil {
		t.Fatal("empty plugin accepted")
	}
	_, err = m.Submit(Spec{Handler: "missing"})
	requireCode(t, err, errs.NotFound)
	_, err = m.Submit(Spec{Handler: ""})
	requireCode(t, err, errs.InvalidArgument)
	_, err = m.Submit(Spec{Handler: "h", Args: json.RawMessage(`{bad`)})
	requireCode(t, err, errs.InvalidArgument)

	if err := m.Register("only", func(ctx context.Context, job *Job, rt Runtime) error { return nil }, "p1"); err != nil {
		t.Fatal(err)
	}
	_, err = m.Submit(Spec{PluginID: "p2", Handler: "only"})
	requireCode(t, err, errs.PermissionDenied)
	_, err = m.Submit(Spec{PluginID: "", Handler: "only"})
	requireCode(t, err, errs.PermissionDenied)
	if _, err := m.Submit(Spec{PluginID: "p1", Handler: "only"}); err != nil {
		t.Fatalf("allowed plugin rejected: %v", err)
	}
}

func TestPersistenceAndRecovery(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	bus := events.New()
	defer bus.Close()
	m, err := NewManager(st, bus, Options{JobsDir: jobsDir, MaxRetries: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Register("h", func(ctx context.Context, job *Job, rt Runtime) error {
		rt.Log("info", "ran")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	queuedJob, err := m.Submit(Spec{PluginID: "p", Handler: "h"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	// Inject a RUNNING job simulating a crash and a WAITING_CONFIRMATION job.
	now := time.Now().UTC()
	runningID := "job-crashed"
	if err := st.Put(Namespace, runningID, &Job{
		ID: runningID, PluginID: "p", Handler: "h", State: StateRunning,
		CreatedAt: now, UpdatedAt: now, LogRef: runningID,
	}); err != nil {
		t.Fatal(err)
	}
	waitingID := "job-waiting"
	if err := st.Put(Namespace, waitingID, &Job{
		ID: waitingID, PluginID: "p", Handler: "h", State: StateWaitingConfirmation,
		CreatedAt: now, UpdatedAt: now, LogRef: waitingID,
	}); err != nil {
		t.Fatal(err)
	}
	// Simulate an existing log file whose size must be discovered.
	if err := os.WriteFile(filepath.Join(jobsDir, runningID+".log"), []byte("old log\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	m2, err := NewManager(st, bus, Options{JobsDir: jobsDir, MaxRetries: 2})
	if err != nil {
		t.Fatalf("recover NewManager: %v", err)
	}
	defer m2.Close()

	q, err := m2.Get(queuedJob.ID)
	if err != nil || q.State != StateQueued {
		t.Fatalf("queued job after restart = %+v, %v", q, err)
	}
	r, err := m2.Get(runningID)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != StateQueued || r.RetryCount != 1 {
		t.Fatalf("crashed job after recovery = %+v", r)
	}
	if r.LogSize != int64(len("old log\n")) {
		t.Fatalf("recovered log size = %d", r.LogSize)
	}
	w, err := m2.Get(waitingID)
	if err != nil || w.State != StateWaitingConfirmation {
		t.Fatalf("waiting job = %+v, %v", w, err)
	}

	if err := m2.Register("h", func(ctx context.Context, job *Job, rt Runtime) error {
		rt.Log("info", "recovered run")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m2.Start()
	waitState(t, m2, queuedJob.ID, StateSucceeded, 3*time.Second)
	done := waitState(t, m2, runningID, StateSucceeded, 3*time.Second)
	if done.RetryCount != 1 {
		t.Fatalf("retry count after recovery run = %d", done.RetryCount)
	}
	time.Sleep(50 * time.Millisecond)
	w, _ = m2.Get(waitingID)
	if w.State != StateWaitingConfirmation {
		t.Fatalf("WAITING_CONFIRMATION job changed state to %s", w.State)
	}
}

func TestRecoveryRetryExhausted(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	now := time.Now().UTC()
	id := "job-exhausted"
	if err := st.Put(Namespace, id, &Job{
		ID: id, PluginID: "p", Handler: "h", State: StateRunning, RetryCount: 2,
		CreatedAt: now, UpdatedAt: now, LogRef: id,
	}); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, MaxRetries: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	job, err := m.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != StateFailed || job.ErrorCode != errs.Internal || job.RetryCount != 2 {
		t.Fatalf("exhausted job = %+v", job)
	}
}

func TestUnknownHandlerRecoveredJobFails(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	now := time.Now().UTC()
	id := "job-unknown"
	if err := st.Put(Namespace, id, &Job{
		ID: id, PluginID: "p", Handler: "does-not-exist", State: StateRunning, RetryCount: 0,
		CreatedAt: now, UpdatedAt: now, LogRef: id,
	}); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, MaxRetries: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.Start()
	done := waitState(t, m, id, StateFailed, 2*time.Second)
	if done.ErrorCode != errs.NotFound {
		t.Fatalf("error code = %q", done.ErrorCode)
	}
}

func TestRetries(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, MaxRetries: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	var calls atomic.Int32
	if err := m.Register("flaky", func(ctx context.Context, job *Job, rt Runtime) error {
		n := calls.Add(1)
		if n <= 2 {
			return (&errs.Error{Code: errs.OSOperationFailed, Message: "temporary"}).Retry()
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Register("permanent", func(ctx context.Context, job *Job, rt Runtime) error {
		return errs.New(errs.InvalidArgument, "bad input")
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Register("alwaysfail", func(ctx context.Context, job *Job, rt Runtime) error {
		calls.Add(1)
		return (&errs.Error{Code: errs.OSOperationFailed, Message: "temp"}).Retry()
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Register("panic", func(ctx context.Context, job *Job, rt Runtime) error {
		panic("boom")
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()

	flaky, err := m.Submit(Spec{PluginID: "p", Handler: "flaky"})
	if err != nil {
		t.Fatal(err)
	}
	done := waitState(t, m, flaky.ID, StateSucceeded, 3*time.Second)
	if done.RetryCount != 2 || calls.Load() != 3 {
		t.Fatalf("flaky job = %+v, calls=%d", done, calls.Load())
	}
	perm, err := m.Submit(Spec{PluginID: "p", Handler: "permanent"})
	if err != nil {
		t.Fatal(err)
	}
	pd := waitState(t, m, perm.ID, StateFailed, 3*time.Second)
	if pd.ErrorCode != errs.InvalidArgument || pd.RetryCount != 0 {
		t.Fatalf("permanent job = %+v", pd)
	}
	calls.Store(0)
	af, err := m.Submit(Spec{PluginID: "p", Handler: "alwaysfail"})
	if err != nil {
		t.Fatal(err)
	}
	ad := waitState(t, m, af.ID, StateFailed, 3*time.Second)
	if ad.ErrorCode != errs.OSOperationFailed || ad.RetryCount != 2 || calls.Load() != 3 {
		t.Fatalf("alwaysfail job = %+v, calls=%d", ad, calls.Load())
	}
	pan, err := m.Submit(Spec{PluginID: "p", Handler: "panic"})
	if err != nil {
		t.Fatal(err)
	}
	pand := waitState(t, m, pan.ID, StateFailed, 3*time.Second)
	if pand.ErrorCode != errs.Internal {
		t.Fatalf("panic job code = %q", pand.ErrorCode)
	}
}

func TestLogPaging(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Register("logger", func(ctx context.Context, job *Job, rt Runtime) error {
		for i := 0; i < 6; i++ {
			rt.Log("INFO", fmt.Sprintf("line-%02d-%s", i, strings.Repeat("x", 60)))
		}
		rt.Log("WARN", "multi\nline\r\nmessage")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	job, err := m.Submit(Spec{Handler: "logger"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, m, job.ID, StateSucceeded, 3*time.Second)
	full, err := m.Logs(job.ID, 0, 0)
	if err != nil {
		t.Fatalf("Logs full: %v", err)
	}
	if len(full) < 200 || !strings.Contains(string(full), "line-05") ||
		!strings.Contains(string(full), "multi line  message") {
		t.Fatalf("full log = %q", full)
	}
	// Paging with a small limit must reconstruct the full log.
	var assembled []byte
	for offset := int64(0); ; offset += 23 {
		page, err := m.Logs(job.ID, offset, 23)
		if err != nil {
			t.Fatalf("Logs page: %v", err)
		}
		if len(page) == 0 {
			break
		}
		if len(page) > 23 {
			t.Fatalf("page too large: %d", len(page))
		}
		assembled = append(assembled, page...)
	}
	if string(assembled) != string(full) {
		t.Fatalf("paged logs differ: %q != %q", assembled, full)
	}
	// Negative offset is clamped to zero.
	neg, err := m.Logs(job.ID, -10, 0)
	if err != nil || string(neg) != string(full) {
		t.Fatalf("negative offset: %v", err)
	}
	// Offset beyond EOF returns empty.
	empty, err := m.Logs(job.ID, int64(len(full))+10, 100)
	if err != nil || len(empty) != 0 {
		t.Fatalf("offset beyond EOF = %q, %v", empty, err)
	}
	// Limit is clamped to MaxLogPage.
	big, err := m.Logs(job.ID, 0, MaxLogPage*10)
	if err != nil || int64(len(big)) > MaxLogPage {
		t.Fatalf("clamped read len=%d err=%v", len(big), err)
	}
	if _, err := m.Logs("missing", 0, 0); err == nil {
		t.Fatal("Logs missing should fail")
	} else {
		requireCode(t, err, errs.NotFound)
	}
	if _, err := m.Logs("../escape", 0, 0); err == nil {
		t.Fatal("Logs traversal id should fail")
	}
}

func TestLogsMissingFileReturnsEmpty(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Register("nolog", func(ctx context.Context, job *Job, rt Runtime) error { return nil }); err != nil {
		t.Fatal(err)
	}
	job, err := m.Submit(Spec{Handler: "nolog"})
	if err != nil {
		t.Fatal(err)
	}
	// Before running the log file does not exist yet.
	data, err := m.Logs(job.ID, 0, 100)
	if err != nil || len(data) != 0 {
		t.Fatalf("Logs missing file = %q, %v", data, err)
	}
}

func TestConcurrencyLimits(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, Workers: 2, PerPlugin: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	var mu sync.Mutex
	activeGlobal := 0
	activePlugin := map[string]int{}
	maxGlobal := 0
	maxPlugin := map[string]int{}
	started := make(chan struct{}, 16)
	if err := m.Register("limited", func(ctx context.Context, job *Job, rt Runtime) error {
		mu.Lock()
		activeGlobal++
		if activeGlobal > maxGlobal {
			maxGlobal = activeGlobal
		}
		activePlugin[job.PluginID]++
		if activePlugin[job.PluginID] > maxPlugin[job.PluginID] {
			maxPlugin[job.PluginID] = activePlugin[job.PluginID]
		}
		mu.Unlock()
		started <- struct{}{}
		time.Sleep(40 * time.Millisecond)
		mu.Lock()
		activeGlobal--
		activePlugin[job.PluginID]--
		mu.Unlock()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	var ids []string
	for i := 0; i < 2; i++ {
		for _, plugin := range []string{"a", "b"} {
			job, err := m.Submit(Spec{PluginID: plugin, Handler: "limited"})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, job.ID)
		}
	}
	for _, id := range ids {
		waitState(t, m, id, StateSucceeded, 5*time.Second)
	}
	mu.Lock()
	mg, mpa, mpb := maxGlobal, maxPlugin["a"], maxPlugin["b"]
	mu.Unlock()
	if mg > 2 {
		t.Fatalf("global concurrency = %d, want <= 2", mg)
	}
	if mpa > 1 || mpb > 1 {
		t.Fatalf("per-plugin concurrency a=%d b=%d, want <= 1", mpa, mpb)
	}
}

func TestCoreJobsUseGlobalWorkers(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, Workers: 2, PerPlugin: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	var active, maxActive atomic.Int32
	if err := m.Register("core", func(ctx context.Context, job *Job, rt Runtime) error {
		n := active.Add(1)
		for {
			old := maxActive.Load()
			if n <= old || maxActive.CompareAndSwap(old, n) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		active.Add(-1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	var ids []string
	for i := 0; i < 4; i++ {
		job, err := m.Submit(Spec{Handler: "core"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, job.ID)
	}
	for _, id := range ids {
		waitState(t, m, id, StateSucceeded, 5*time.Second)
	}
	if ma := maxActive.Load(); ma > 2 {
		t.Fatalf("core jobs concurrency = %d, want <= 2", ma)
	}
}

func TestCloseRequeuesRunning(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	if err := m.Register("block", func(ctx context.Context, job *Job, rt Runtime) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	job, err := m.Submit(Spec{PluginID: "p", Handler: "block"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	got, err := m.Get(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateQueued {
		t.Fatalf("job after graceful Close = %+v, want QUEUED", got)
	}
	// A new manager on the same store picks the job up and runs it.
	m2, err := NewManager(st, nil, Options{JobsDir: jobsDir})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	if err := m2.Register("block", func(ctx context.Context, job *Job, rt Runtime) error {
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m2.Start()
	waitState(t, m2, job.ID, StateSucceeded, 3*time.Second)
}

func TestListOrderAndLimit(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Register("h", func(ctx context.Context, job *Job, rt Runtime) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := m.Submit(Spec{Handler: "h", RequestID: fmt.Sprintf("r%d", i)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	all, err := m.List(0)
	if err != nil || len(all) != 3 {
		t.Fatalf("List(0) = %d, %v", len(all), err)
	}
	if !all[0].CreatedAt.After(all[1].CreatedAt) && !all[0].CreatedAt.Equal(all[1].CreatedAt) {
		t.Fatalf("List not newest first: %v", all[0].CreatedAt)
	}
	limited, err := m.List(2)
	if err != nil || len(limited) != 2 {
		t.Fatalf("List(2) = %d, %v", len(limited), err)
	}
	// Mutating returned snapshots must not affect manager state.
	limited[0].State = StateFailed
	again, _ := m.Get(limited[0].ID)
	if again.State != StateQueued {
		t.Fatal("List returned internal pointer")
	}
}

func TestNewManagerValidation(t *testing.T) {
	if _, err := NewManager(nil, nil, Options{}); err == nil {
		t.Fatal("nil store accepted")
	}
	dataDir, _ := testDirs(t)
	st := openStore(t, dataDir)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen read-only.
	ro, err := storage.Open(dataDir, storage.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := NewManager(ro, nil, Options{JobsDir: filepath.Join(t.TempDir(), "jobs")}); !errors.Is(err, storage.ErrReadOnly) {
		t.Fatalf("NewManager on read-only store = %v, want ErrReadOnly", err)
	}
}
