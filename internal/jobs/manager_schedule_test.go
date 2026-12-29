package jobs

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

func waitFor(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if fn() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestScheduledSubmitDueRecurrenceCancel(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, ScheduleTick: 2 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	var calls atomic.Int32
	if err := m.Register("sched", func(ctx context.Context, job *Job, rt Runtime) error {
		if job.Schedule != "@every 40ms" {
			return errs.New(errs.Internal, "handler saw wrong schedule")
		}
		calls.Add(1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := m.Submit(Spec{PluginID: "p", Handler: "sched", Schedule: "@every 0s"}); err == nil {
		t.Fatal("invalid schedule accepted")
	} else {
		requireCode(t, err, errs.InvalidArgument)
	}
	bad, err := m.List(10)
	if err != nil || len(bad) != 0 {
		t.Fatalf("invalid schedule was persisted: %v, %v", bad, err)
	}

	job, err := m.Submit(Spec{
		PluginID: "p", UserID: "u", Handler: "sched", Schedule: "@every 40ms", Args: []byte(`{"x":1}`),
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if job.Schedule != "@every 40ms" || job.NextRunAt.IsZero() || !job.NextRunAt.After(time.Now()) {
		t.Fatalf("submitted scheduled job = %+v", job)
	}
	if job.State != StateQueued || job.State.Terminal() {
		t.Fatalf("submitted scheduled state = %s", job.State)
	}
	if job.NextRunAt.Location() != time.UTC {
		t.Fatalf("next_run_at location = %v", job.NextRunAt.Location())
	}

	got, err := m.Get(job.ID)
	if err != nil || got.Schedule != "@every 40ms" || !got.NextRunAt.Equal(job.NextRunAt) {
		t.Fatalf("Get scheduled job = %+v, %v", got, err)
	}
	list, err := m.List(10)
	if err != nil || len(list) != 1 || list[0].ID != job.ID || list[0].Schedule != "@every 40ms" || list[0].NextRunAt.IsZero() {
		t.Fatalf("List scheduled = %+v, %v", list, err)
	}

	// Not started yet: nothing runs, even if the due time passes.
	time.Sleep(60 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatalf("scheduled job ran before Start: %d", calls.Load())
	}

	m.Start()
	waitFor(t, 3*time.Second, "first scheduled run", func() bool { return calls.Load() >= 1 })
	waitFor(t, 3*time.Second, "second scheduled run", func() bool { return calls.Load() >= 2 })

	// After an occurrence the job is rescheduled, not terminal.
	waitFor(t, 2*time.Second, "recurring job rescheduled", func() bool {
		j, err := m.Get(job.ID)
		return err == nil && j.State == StateQueued && j.Schedule == "@every 40ms" &&
			!j.NextRunAt.IsZero() && j.NextRunAt.After(time.Now().Add(-time.Second)) && j.ErrorCode == ""
	})

	if err := m.Cancel(job.ID); err != nil {
		t.Fatalf("Cancel scheduled: %v", err)
	}
	done, err := m.Get(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != StateCancelled || done.ErrorCode != errs.TaskCancelled || !done.NextRunAt.IsZero() {
		t.Fatalf("cancelled scheduled job = %+v", done)
	}
	if err := m.Cancel(job.ID); err != nil {
		t.Fatalf("Cancel already cancelled scheduled: %v", err)
	}
	before := calls.Load()
	time.Sleep(120 * time.Millisecond)
	if calls.Load() != before {
		t.Fatalf("cancelled scheduled job kept running: %d -> %d", before, calls.Load())
	}
}

func TestScheduledCancelBeforeFirstRun(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, ScheduleTick: 2 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	var calls atomic.Int32
	if err := m.Register("h", func(ctx context.Context, job *Job, rt Runtime) error {
		calls.Add(1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	job, err := m.Submit(Spec{PluginID: "p", Handler: "h", Schedule: "@every 1h"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Cancel(job.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	got, err := m.Get(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateCancelled || got.ErrorCode != errs.TaskCancelled || !got.NextRunAt.IsZero() {
		t.Fatalf("cancelled before due = %+v", got)
	}
	time.Sleep(80 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatalf("cancelled schedule ran %d times", calls.Load())
	}
}

func TestScheduledPersistenceAndRestart(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m1, err := NewManager(st, nil, Options{JobsDir: jobsDir, ScheduleTick: 2 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	reg := func(m *Manager) {
		t.Helper()
		if err := m.Register("persist", func(ctx context.Context, job *Job, rt Runtime) error {
			calls.Add(1)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	reg(m1)
	job, err := m1.Submit(Spec{PluginID: "p", Handler: "persist", Schedule: "@every 120ms"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m1.Close(); err != nil {
		t.Fatal(err)
	}

	m2, err := NewManager(st, nil, Options{JobsDir: jobsDir, ScheduleTick: 2 * time.Millisecond})
	if err != nil {
		t.Fatalf("restart NewManager: %v", err)
	}
	defer m2.Close()
	reg(m2)
	got, err := m2.Get(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Schedule != "@every 120ms" || !got.NextRunAt.Equal(job.NextRunAt) {
		t.Fatalf("restored schedule = %+v, want schedule %q next %s", got, job.Schedule, job.NextRunAt)
	}
	if got.State != StateQueued {
		t.Fatalf("restored state = %s", got.State)
	}
	m2.Start()
	waitFor(t, 3*time.Second, "restored scheduled job run", func() bool { return calls.Load() >= 1 })
	waitFor(t, 2*time.Second, "restored job rescheduled", func() bool {
		j, err := m2.Get(job.ID)
		return err == nil && j.State == StateQueued && j.Schedule == "@every 120ms" && !j.NextRunAt.IsZero()
	})
	if err := m2.Cancel(job.ID); err != nil {
		t.Fatal(err)
	}
}

func TestScheduledPastDueRunsPromptlyOnce(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	now := time.Now().UTC()
	id := "job-past-due"
	if err := st.Put(Namespace, id, &Job{
		ID: id, PluginID: "p", Handler: "h", State: StateQueued,
		Schedule: "@every 1m", NextRunAt: now.Add(-2 * time.Hour),
		CreatedAt: now, UpdatedAt: now, LogRef: id,
	}); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, ScheduleTick: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	var calls atomic.Int32
	if err := m.Register("h", func(ctx context.Context, job *Job, rt Runtime) error {
		calls.Add(1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	waitFor(t, 2*time.Second, "past-due job run", func() bool { return calls.Load() >= 1 })
	// A long outage must not trigger a burst of catch-up executions.
	time.Sleep(120 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("past-due job ran %d times, want 1 catch-up run", got)
	}
	waitFor(t, time.Second, "past-due job scheduled in future", func() bool {
		j, err := m.Get(id)
		return err == nil && j.State == StateQueued && j.Schedule == "@every 1m" &&
			j.NextRunAt.After(time.Now())
	})
	if err := m.Cancel(id); err != nil {
		t.Fatal(err)
	}
}

func TestScheduledRunningCrashRecovery(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	now := time.Now().UTC()
	freshID := "job-running-fresh"
	exhaustedID := "job-running-exhausted"
	for _, j := range []*Job{
		{
			ID: freshID, PluginID: "p", Handler: "h", State: StateRunning,
			Schedule: "@every 1m", CreatedAt: now, UpdatedAt: now, LogRef: freshID,
		},
		{
			ID: exhaustedID, PluginID: "p", Handler: "h", State: StateRunning,
			Schedule: "@every 1m", RetryCount: 2, CreatedAt: now, UpdatedAt: now, LogRef: exhaustedID,
		},
	} {
		if err := st.Put(Namespace, j.ID, j); err != nil {
			t.Fatal(err)
		}
	}
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, MaxRetries: 2, ScheduleTick: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	fresh, err := m.Get(freshID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.State != StateQueued || fresh.RetryCount != 1 || fresh.ErrorCode != "" ||
		fresh.NextRunAt.IsZero() || !fresh.NextRunAt.After(time.Now()) {
		t.Fatalf("recovered fresh scheduled job = %+v", fresh)
	}
	exhausted, err := m.Get(exhaustedID)
	if err != nil {
		t.Fatal(err)
	}
	if exhausted.State != StateQueued || exhausted.RetryCount != 2 || exhausted.ErrorCode != errs.Internal ||
		exhausted.NextRunAt.IsZero() || !exhausted.NextRunAt.After(time.Now()) {
		t.Fatalf("recovered exhausted scheduled job = %+v", exhausted)
	}
	var calls atomic.Int32
	if err := m.Register("h", func(ctx context.Context, job *Job, rt Runtime) error {
		calls.Add(1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	time.Sleep(60 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatalf("recovered scheduled jobs ran before next occurrence: %d", calls.Load())
	}
	for _, id := range []string{freshID, exhaustedID} {
		if err := m.Cancel(id); err != nil {
			t.Fatalf("Cancel %s: %v", id, err)
		}
	}
}

func TestScheduledFailureReschedulesAndRecordsError(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, MaxRetries: 3, ScheduleTick: 2 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	var failCalls, panicCalls, flakyCalls, flakyOK atomic.Int32
	if err := m.Register("fail", func(ctx context.Context, job *Job, rt Runtime) error {
		failCalls.Add(1)
		return (&errs.Error{Code: errs.OSOperationFailed, Message: "temporary"}).Retry()
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Register("panic", func(ctx context.Context, job *Job, rt Runtime) error {
		panicCalls.Add(1)
		panic("boom")
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Register("flaky", func(ctx context.Context, job *Job, rt Runtime) error {
		n := flakyCalls.Add(1)
		if n == 1 {
			return (&errs.Error{Code: errs.OSOperationFailed, Message: "temporary"}).Retry()
		}
		flakyOK.Add(1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	failJob, err := m.Submit(Spec{PluginID: "p", Handler: "fail", Schedule: "@every 25ms"})
	if err != nil {
		t.Fatal(err)
	}
	panicJob, err := m.Submit(Spec{PluginID: "p2", Handler: "panic", Schedule: "@every 25ms"})
	if err != nil {
		t.Fatal(err)
	}
	flakyJob, err := m.Submit(Spec{PluginID: "p3", Handler: "flaky", Schedule: "@every 20ms"})
	if err != nil {
		t.Fatal(err)
	}
	m.Start()

	waitFor(t, 3*time.Second, "failed occurrences", func() bool { return failCalls.Load() >= 3 })
	waitFor(t, 2*time.Second, "failed job rescheduled with error", func() bool {
		j, err := m.Get(failJob.ID)
		return err == nil && j.State == StateQueued && !j.State.Terminal() &&
			j.ErrorCode == errs.OSOperationFailed && j.RetryCount > 0 && j.RetryCount <= 3 &&
			j.NextRunAt.After(time.Now()) && j.Schedule == "@every 25ms"
	})

	waitFor(t, 3*time.Second, "panicking occurrences", func() bool { return panicCalls.Load() >= 2 })
	waitFor(t, 2*time.Second, "panic job rescheduled with error", func() bool {
		j, err := m.Get(panicJob.ID)
		return err == nil && j.State == StateQueued && j.ErrorCode == errs.Internal &&
			j.RetryCount > 0 && j.NextRunAt.After(time.Now())
	})

	// A success clears the last error and consecutive-failure retry count.
	waitFor(t, 3*time.Second, "flaky success", func() bool { return flakyOK.Load() >= 1 })
	waitFor(t, 2*time.Second, "flaky job rescheduled after success", func() bool {
		j, err := m.Get(flakyJob.ID)
		return err == nil && j.State == StateQueued && j.ErrorCode == "" &&
			j.RetryCount == 0 && j.Progress == 100 && j.NextRunAt.After(time.Now())
	})

	for _, id := range []string{failJob.ID, panicJob.ID, flakyJob.ID} {
		if err := m.Cancel(id); err != nil {
			t.Fatalf("Cancel %s: %v", id, err)
		}
		waitFor(t, 2*time.Second, "job cancelled", func() bool {
			j, err := m.Get(id)
			return err == nil && j.State == StateCancelled
		})
	}
}

func TestScheduledTimeoutReschedules(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{
		JobsDir: jobsDir, DefaultTimeout: 20 * time.Millisecond, ScheduleTick: 2 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	var calls atomic.Int32
	if err := m.Register("slow", func(ctx context.Context, job *Job, rt Runtime) error {
		calls.Add(1)
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	job, err := m.Submit(Spec{PluginID: "p", Handler: "slow", Schedule: "@every 30ms"})
	if err != nil {
		t.Fatal(err)
	}
	m.Start()
	waitFor(t, 3*time.Second, "timed out occurrences", func() bool { return calls.Load() >= 2 })
	waitFor(t, 2*time.Second, "timeout job rescheduled", func() bool {
		j, err := m.Get(job.ID)
		return err == nil && j.State == StateQueued && j.ErrorCode == errs.TaskTimeout &&
			j.NextRunAt.After(time.Now())
	})
	if err := m.Cancel(job.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, "timeout job cancelled", func() bool {
		j, err := m.Get(job.ID)
		return err == nil && j.State == StateCancelled
	})
}

func TestScheduledQueueBoundsInteraction(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{
		JobsDir: jobsDir, MaxQueue: 1, Workers: 1, PerPlugin: 2, ScheduleTick: 2 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	started := make(chan struct{}, 4)
	release := make(chan struct{})
	if err := m.Register("block", func(ctx context.Context, job *Job, rt Runtime) error {
		started <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}); err != nil {
		t.Fatal(err)
	}
	var schedCalls atomic.Int32
	if err := m.Register("sched", func(ctx context.Context, job *Job, rt Runtime) error {
		schedCalls.Add(1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()

	blocker, err := m.Submit(Spec{PluginID: "p", Handler: "block"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("blocker did not start")
	}
	queued, err := m.Submit(Spec{PluginID: "p", Handler: "block"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	queueLen := len(m.queue)
	m.mu.Unlock()
	if queueLen != 1 {
		t.Fatalf("queue length = %d, want 1", queueLen)
	}
	// One-off submissions still fail when the queue is full.
	_, err = m.Submit(Spec{PluginID: "p", Handler: "sched"})
	requireCode(t, err, errs.Conflict)

	sched, err := m.Submit(Spec{PluginID: "p", Handler: "sched", Schedule: "@every 5ms"})
	if err != nil {
		t.Fatalf("scheduled Submit with full queue: %v", err)
	}
	// The scheduled job becomes due but must wait for queue capacity and must
	// not be dropped or executed while the bounded queue is full.
	time.Sleep(60 * time.Millisecond)
	if schedCalls.Load() != 0 {
		t.Fatalf("scheduled job bypassed full queue: %d calls", schedCalls.Load())
	}
	m.mu.Lock()
	queueLen = len(m.queue)
	m.mu.Unlock()
	if queueLen != 1 {
		t.Fatalf("queue length while due job waits = %d, want 1", queueLen)
	}
	pending, err := m.Get(sched.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pending.State != StateQueued || pending.NextRunAt.IsZero() || pending.NextRunAt.After(time.Now()) {
		t.Fatalf("due scheduled job waiting for capacity = %+v", pending)
	}

	close(release)
	waitState(t, m, blocker.ID, StateSucceeded, 2*time.Second)
	waitState(t, m, queued.ID, StateSucceeded, 2*time.Second)
	waitFor(t, 2*time.Second, "scheduled job to run after queue drains", func() bool {
		return schedCalls.Load() >= 1
	})
	if err := m.Cancel(sched.ID); err != nil {
		t.Fatal(err)
	}
}

func TestScheduledConcurrencyLimits(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{
		JobsDir: jobsDir, Workers: 2, PerPlugin: 1, MaxQueue: 8, ScheduleTick: 2 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	var mu sync.Mutex
	activeGlobal := 0
	maxGlobal := 0
	activeByPlugin := map[string]int{}
	maxByPlugin := map[string]int{}
	counts := map[string]int{}
	if err := m.Register("track", func(ctx context.Context, job *Job, rt Runtime) error {
		mu.Lock()
		activeGlobal++
		if activeGlobal > maxGlobal {
			maxGlobal = activeGlobal
		}
		activeByPlugin[job.PluginID]++
		if activeByPlugin[job.PluginID] > maxByPlugin[job.PluginID] {
			maxByPlugin[job.PluginID] = activeByPlugin[job.PluginID]
		}
		counts[job.PluginID]++
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		activeGlobal--
		activeByPlugin[job.PluginID]--
		mu.Unlock()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	var ids []string
	for _, plugin := range []string{"a", "b", "a", "b"} {
		job, err := m.Submit(Spec{PluginID: plugin, Handler: "track", Schedule: "@every 5ms"})
		if err != nil {
			t.Fatalf("Submit %s: %v", plugin, err)
		}
		ids = append(ids, job.ID)
	}
	// Per-plugin limit 1 and two concurrent scheduled jobs for each plugin
	// must serialize within a plugin.
	waitFor(t, 4*time.Second, "scheduled occurrences for both plugins", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return counts["a"] >= 2 && counts["b"] >= 2
	})
	mu.Lock()
	mg := maxGlobal
	ma := maxByPlugin["a"]
	mb := maxByPlugin["b"]
	mu.Unlock()
	if mg > 2 {
		t.Fatalf("global concurrency = %d, want <= 2", mg)
	}
	if ma > 1 || mb > 1 {
		t.Fatalf("per-plugin concurrency a=%d b=%d, want <= 1", ma, mb)
	}
	for _, id := range ids {
		if err := m.Cancel(id); err != nil {
			t.Fatalf("Cancel %s: %v", id, err)
		}
		waitFor(t, 2*time.Second, "scheduled job cancelled", func() bool {
			j, err := m.Get(id)
			return err == nil && j.State == StateCancelled
		})
	}
}

func TestScheduledNoPerJobGoroutinesOrBusyRun(t *testing.T) {
	dataDir, jobsDir := testDirs(t)
	st := openStore(t, dataDir)
	m, err := NewManager(st, nil, Options{JobsDir: jobsDir, Workers: 1, ScheduleTick: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	var calls atomic.Int32
	if err := m.Register("h", func(ctx context.Context, job *Job, rt Runtime) error {
		calls.Add(1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.Start()
	time.Sleep(30 * time.Millisecond)
	baseline := runtime.NumGoroutine()
	const n = 50
	var first *Job
	for i := 0; i < n; i++ {
		job, err := m.Submit(Spec{PluginID: "p", Handler: "h", Schedule: "@every 1h"})
		if err != nil {
			t.Fatalf("Submit %d: %v", i, err)
		}
		if first == nil {
			first = job
		}
	}
	time.Sleep(120 * time.Millisecond)
	if got := runtime.NumGoroutine(); got-baseline > 5 {
		t.Fatalf("goroutines grew from %d to %d for %d scheduled jobs", baseline, got, n)
	}
	if calls.Load() != 0 {
		t.Fatalf("future @every jobs ran early: %d calls", calls.Load())
	}
	got, err := m.Get(first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Schedule != "@every 1h" || got.NextRunAt.Before(time.Now()) {
		t.Fatalf("future scheduled job = %+v", got)
	}
}
