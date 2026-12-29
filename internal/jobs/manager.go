package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/events"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

// TopicJob is the event bus topic published for job state/progress changes.
const TopicJob = "job"

type registeredHandler struct {
	fn      Handler
	plugins map[string]struct{} // nil means any plugin (including core jobs)
}

type runningJob struct {
	cancel          context.CancelFunc
	cancelRequested bool
}

// Manager owns the persistent job queue, its worker goroutines and handlers.
// It is safe for concurrent use.
type Manager struct {
	st   *storage.Store
	bus  *events.Bus
	opts Options
	dir  string

	mu              sync.Mutex
	cond            *sync.Cond
	jobs            map[string]*Job
	queue           []string
	running         map[string]*runningJob
	runningByPlugin map[string]int
	handlers        map[string]*registeredHandler
	started         bool
	closed          bool
	baseCtx         context.Context
	baseCancel      context.CancelFunc
	wg              sync.WaitGroup
}

// NewManager loads persisted jobs and prepares the job manager. Call Start to
// launch workers. Jobs that were RUNNING at the previous shutdown/crash are
// moved back to QUEUED (retry counted, bounded by Options.MaxRetries) or
// FAILED once retries are exhausted. WAITING_CONFIRMATION jobs are preserved.
func NewManager(st *storage.Store, bus *events.Bus, opts Options) (*Manager, error) {
	if st == nil {
		return nil, errs.Invalid("storage 不能为空")
	}
	if st.ReadOnly() {
		return nil, storage.ErrReadOnly
	}
	opts = opts.Resolve()
	dir := filepath.Clean(opts.JobsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("jobs: create jobs dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("jobs: chmod jobs dir: %w", err)
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	m := &Manager{
		st:              st,
		bus:             bus,
		opts:            opts,
		dir:             dir,
		jobs:            make(map[string]*Job),
		running:         make(map[string]*runningJob),
		runningByPlugin: make(map[string]int),
		handlers:        make(map[string]*registeredHandler),
		baseCtx:         baseCtx,
		baseCancel:      baseCancel,
	}
	m.cond = sync.NewCond(&m.mu)

	items, err := st.List(Namespace, "")
	if err != nil {
		baseCancel()
		return nil, fmt.Errorf("jobs: load persisted jobs: %w", err)
	}
	now := time.Now().UTC()
	queued := make([]*Job, 0, len(items))
	for _, it := range items {
		var job Job
		if err := json.Unmarshal(it.Value, &job); err != nil {
			baseCancel()
			return nil, fmt.Errorf("jobs: decode job %q: %w", it.Key, err)
		}
		if job.ID == "" {
			job.ID = it.Key
		}
		if !validJobID(job.ID) || job.ID != it.Key {
			baseCancel()
			return nil, fmt.Errorf("jobs: invalid job id %q", it.Key)
		}
		if job.LogRef == "" || !validJobID(job.LogRef) {
			job.LogRef = job.ID
		}
		if job.Handler == "" {
			baseCancel()
			return nil, fmt.Errorf("jobs: job %q has no handler", job.ID)
		}
		var sched *Schedule
		if job.Schedule != "" {
			parsed, err := parseSchedule(job.Schedule)
			if err != nil {
				baseCancel()
				return nil, fmt.Errorf("jobs: job %q has invalid schedule: %w", job.ID, err)
			}
			job.Schedule = strings.TrimSpace(job.Schedule)
			sched = parsed
		}
		if job.State == "" {
			job.State = StateQueued
		}
		if info, err := os.Stat(m.logPath(job.LogRef)); err == nil {
			job.LogSize = info.Size()
		}
		changed := false
		switch job.State {
		case StateRunning:
			if sched != nil {
				// A recurring job interrupted by a crash/shutdown is never
				// made terminal: reschedule its next occurrence.
				next := sched.Next(now)
				if next.IsZero() {
					job.State = StateFailed
					job.ErrorCode = errs.Internal
					job.NextRunAt = time.Time{}
				} else {
					job.State = StateQueued
					job.NextRunAt = next
					job.Progress = 0
					if job.RetryCount < m.opts.MaxRetries {
						job.RetryCount++
						job.ErrorCode = ""
					} else {
						job.ErrorCode = errs.Internal
					}
				}
			} else {
				if job.RetryCount < m.opts.MaxRetries {
					job.RetryCount++
					job.State = StateQueued
					job.ErrorCode = ""
				} else {
					job.State = StateFailed
					job.ErrorCode = errs.Internal
				}
			}
			job.UpdatedAt = now
			changed = true
		}
		if changed {
			if err := st.Put(Namespace, job.ID, &job); err != nil {
				baseCancel()
				return nil, fmt.Errorf("jobs: persist recovered job %q: %w", job.ID, err)
			}
			if m.bus != nil {
				m.bus.Publish(TopicJob, cloneJob(&job))
			}
		}
		m.jobs[job.ID] = &job
		if job.State == StateQueued {
			// Scheduled jobs waiting for their next_run_at are not placed in
			// the worker queue until they become due; due-queued jobs
			// (next_run_at cleared) and all one-off jobs are queued now.
			if job.Schedule == "" || job.NextRunAt.IsZero() {
				queued = append(queued, &job)
			}
		}
	}
	sort.Slice(queued, func(i, j int) bool {
		if !queued[i].CreatedAt.Equal(queued[j].CreatedAt) {
			return queued[i].CreatedAt.Before(queued[j].CreatedAt)
		}
		return queued[i].ID < queued[j].ID
	})
	for _, j := range queued {
		m.queue = append(m.queue, j.ID)
	}
	return m, nil
}

// Register associates a handler name with an implementation. When plugins is
// non-empty the handler may only be used by jobs whose PluginID is in that
// list. Registering the same name again replaces the previous registration.
func (m *Manager) Register(name string, h Handler, plugins ...string) error {
	if strings.TrimSpace(name) == "" {
		return errs.Invalid("handler 名称不能为空")
	}
	if h == nil {
		return errs.Invalid("handler 不能为空")
	}
	var allowed map[string]struct{}
	if len(plugins) > 0 {
		allowed = make(map[string]struct{}, len(plugins))
		for _, p := range plugins {
			if strings.TrimSpace(p) == "" {
				return errs.Invalid("插件 ID 不能为空")
			}
			allowed[p] = struct{}{}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errs.New(errs.Conflict, "任务管理器已关闭")
	}
	m.handlers[name] = &registeredHandler{fn: h, plugins: allowed}
	return nil
}

// Start launches the worker goroutines. It is idempotent and a no-op after
// Close.
func (m *Manager) Start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started || m.closed {
		return
	}
	m.started = true
	for i := 0; i < m.opts.Workers; i++ {
		m.wg.Add(1)
		go m.worker()
	}
	m.wg.Add(1)
	go m.schedulerLoop()
	m.cond.Broadcast()
}

// Submit validates and persists a new queued job. It fails with CONFLICT when
// the bounded queue is full.
func (m *Manager) Submit(spec Spec) (*Job, error) {
	if strings.TrimSpace(spec.Handler) == "" {
		return nil, errs.Invalid("handler 不能为空")
	}
	if len(spec.Args) > 0 && !json.Valid(spec.Args) {
		return nil, errs.Invalid("args 不是合法 JSON")
	}
	scheduleExpr := strings.TrimSpace(spec.Schedule)
	var sched *Schedule
	if scheduleExpr != "" {
		parsed, err := ParseSchedule(scheduleExpr)
		if err != nil {
			return nil, err
		}
		sched = parsed
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errs.New(errs.Conflict, "任务管理器已关闭")
	}
	rh, ok := m.handlers[spec.Handler]
	if !ok {
		return nil, errs.New(errs.NotFound, "handler 未注册")
	}
	if rh.plugins != nil {
		if _, allowed := rh.plugins[spec.PluginID]; !allowed {
			return nil, errs.New(errs.PermissionDenied, "handler 不允许该插件调用")
		}
	}
	// Scheduled jobs wait for their next occurrence and only consume a queue
	// slot when they become due, so they are not rejected on submission.
	if sched == nil && len(m.queue) >= m.opts.MaxQueue {
		return nil, errs.New(errs.Conflict, "任务队列已满")
	}
	id, err := m.newJobIDLocked()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var args json.RawMessage
	if len(spec.Args) > 0 {
		args = append(json.RawMessage(nil), spec.Args...)
	}
	job := &Job{
		ID:        id,
		PluginID:  spec.PluginID,
		UserID:    spec.UserID,
		Handler:   spec.Handler,
		State:     StateQueued,
		Args:      args,
		CreatedAt: now,
		UpdatedAt: now,
		RequestID: spec.RequestID,
		LogRef:    id,
		Schedule:  scheduleExpr,
	}
	if sched != nil {
		job.NextRunAt = sched.Next(now)
		if job.NextRunAt.IsZero() {
			return nil, errs.Invalid("schedule 无法计算下一次运行时间")
		}
	}
	if err := m.saveLocked(job); err != nil {
		return nil, fmt.Errorf("jobs: persist job: %w", err)
	}
	m.jobs[id] = job
	if sched == nil {
		m.queue = append(m.queue, id)
	}
	m.publishLocked(job)
	if sched == nil {
		m.cond.Signal()
	}
	return cloneJob(job), nil
}

// Get returns a snapshot of a job. Missing jobs return NOT_FOUND.
func (m *Manager) Get(id string) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok {
		return nil, errs.New(errs.NotFound, "任务不存在")
	}
	return cloneJob(job), nil
}

// List returns job snapshots ordered by creation time (newest first). A limit
// of 0 uses 100; limits above 1000 are clamped to 1000.
func (m *Manager) List(limit int) ([]*Job, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Job, 0, len(m.jobs))
	for _, job := range m.jobs {
		out = append(out, cloneJob(job))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Cancel cancels a queued, waiting or running job. Cancellation propagates
// through the job context; the final CANCELLED state is recorded when the
// handler returns. A missing job returns NOT_FOUND, an already-finished job
// returns CONFLICT, and cancelling an already CANCELLED job is a no-op.
func (m *Manager) Cancel(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok {
		return errs.New(errs.NotFound, "任务不存在")
	}
	if job.State == StateCancelled {
		return nil
	}
	if job.State.Terminal() {
		return errs.New(errs.Conflict, "任务已结束")
	}
	if rj, ok := m.running[id]; ok {
		rj.cancelRequested = true
		rj.cancel()
		return nil
	}
	if job.State == StateQueued {
		m.removeQueuedLocked(id)
	}
	job.State = StateCancelled
	job.ErrorCode = errs.TaskCancelled
	job.NextRunAt = time.Time{}
	job.UpdatedAt = time.Now().UTC()
	_ = m.saveLocked(job)
	m.publishLocked(job)
	m.cond.Broadcast()
	return nil
}

// Logs reads a bounded page of a job's append-only log file. A limit of 0
// uses DefaultLogPage and limits above MaxLogPage are clamped. Negative
// offsets are treated as zero; offsets beyond the end return an empty slice.
func (m *Manager) Logs(id string, offset, limit int64) ([]byte, error) {
	if !validJobID(id) {
		return nil, errs.New(errs.NotFound, "任务不存在")
	}
	m.mu.Lock()
	job, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return nil, errs.New(errs.NotFound, "任务不存在")
	}
	logRef := job.LogRef
	m.mu.Unlock()
	if logRef == "" || !validJobID(logRef) {
		logRef = id
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = DefaultLogPage
	}
	if limit > MaxLogPage {
		limit = MaxLogPage
	}
	f, err := os.Open(m.logPath(logRef))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []byte{}, nil
		}
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if offset >= size {
		return []byte{}, nil
	}
	n := limit
	if size-offset < n {
		n = size - offset
	}
	buf := make([]byte, n)
	read, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:read], nil
}

// Close stops accepting work, cancels running job contexts and waits for
// workers. Interrupted RUNNING jobs are recorded back as QUEUED so a future
// Manager can recover them; queued jobs remain queued. Close is idempotent.
func (m *Manager) Close() error {
	m.mu.Lock()
	already := m.closed
	m.closed = true
	if !already {
		m.baseCancel()
		m.cond.Broadcast()
	}
	m.mu.Unlock()
	m.wg.Wait()
	return nil
}

// schedulerLoop is the single goroutine that promotes due recurring jobs into
// the normal bounded worker queue. It uses one ticker and never creates
// per-job goroutines.
func (m *Manager) schedulerLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(m.opts.ScheduleTick)
	defer ticker.Stop()
	m.promoteDueSchedules()
	for {
		select {
		case <-m.baseCtx.Done():
			return
		case <-ticker.C:
			m.promoteDueSchedules()
		}
	}
}

// promoteDueSchedules enqueues scheduled jobs whose NextRunAt has passed,
// earliest first, while respecting the bounded queue capacity. Due jobs that
// cannot be enqueued stay scheduled (with their past NextRunAt) and are
// retried on the next tick; their NextRunAt is cleared once enqueued so they
// are never enqueued twice.
func (m *Manager) promoteDueSchedules() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	now := time.Now().UTC()
	var due []*Job
	for _, job := range m.jobs {
		if job.Schedule == "" || job.State != StateQueued || job.NextRunAt.IsZero() || job.NextRunAt.After(now) {
			continue
		}
		due = append(due, job)
	}
	if len(due) == 0 {
		return
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].NextRunAt.Equal(due[j].NextRunAt) {
			return due[i].NextRunAt.Before(due[j].NextRunAt)
		}
		return due[i].ID < due[j].ID
	})
	promoted := false
	for _, job := range due {
		if len(m.queue) >= m.opts.MaxQueue {
			break
		}
		job.NextRunAt = time.Time{}
		job.UpdatedAt = now
		_ = m.saveLocked(job)
		m.queue = append(m.queue, job.ID)
		m.publishLocked(job)
		promoted = true
	}
	if promoted {
		m.cond.Broadcast()
	}
}

func (m *Manager) worker() {
	defer m.wg.Done()
	for {
		m.mu.Lock()
		var (
			job    *Job
			snap   *Job
			rh     *registeredHandler
			ctx    context.Context
			cancel context.CancelFunc
		)
		for {
			if m.closed {
				m.mu.Unlock()
				return
			}
			idx := m.nextRunnableLocked()
			if idx < 0 {
				m.cond.Wait()
				continue
			}
			id := m.queue[idx]
			m.queue = append(m.queue[:idx], m.queue[idx+1:]...)
			candidate := m.jobs[id]
			if candidate == nil || candidate.State != StateQueued {
				continue
			}
			job = candidate
			snap = cloneJob(job)
			rh = m.handlers[job.Handler]
			if job.Schedule != "" {
				job.Progress = 0
			}
			job.State = StateRunning
			job.UpdatedAt = time.Now().UTC()
			ctx, cancel = m.newJobContext()
			m.running[id] = &runningJob{cancel: cancel}
			if job.PluginID != "" {
				m.runningByPlugin[job.PluginID]++
			}
			_ = m.saveLocked(job)
			m.publishLocked(job)
			m.mu.Unlock()
			break
		}
		m.execute(job, snap, rh, ctx, cancel)
	}
}

func (m *Manager) execute(job *Job, snap *Job, rh *registeredHandler, ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	rt := newJobRuntime(m, job.ID, ctx)
	rt.open()
	var handlerErr error
	if rh == nil || rh.fn == nil {
		handlerErr = errs.New(errs.NotFound, "handler 未注册")
	} else {
		handlerErr = callHandler(ctx, rh.fn, snap, rt)
	}
	rt.close()

	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	job.UpdatedAt = now
	rj := m.running[job.ID]
	userCancelled := rj != nil && rj.cancelRequested

	switch {
	case userCancelled:
		job.State = StateCancelled
		job.ErrorCode = errs.TaskCancelled
		job.NextRunAt = time.Time{}
	case m.closed:
		// Graceful shutdown: leave the job recoverable on restart.
		job.State = StateQueued
		job.UpdatedAt = now
		if job.Schedule != "" {
			job.Progress = 0
		}
		m.queue = append(m.queue, job.ID)
	case job.Schedule != "":
		m.finishRecurringLocked(job, now, ctx.Err(), handlerErr)
	case ctx.Err() == context.DeadlineExceeded:
		job.State = StateFailed
		job.ErrorCode = errs.TaskTimeout
	case handlerErr != nil:
		code := errs.Internal
		retryable := false
		var e *errs.Error
		if errors.As(handlerErr, &e) {
			if e.Code != "" {
				code = e.Code
			}
			retryable = e.Retryable
		}
		if retryable && job.RetryCount < m.opts.MaxRetries {
			job.RetryCount++
			job.State = StateQueued
			job.Progress = 0
			job.ErrorCode = ""
			m.queue = append(m.queue, job.ID)
		} else {
			job.State = StateFailed
			job.ErrorCode = code
		}
	default:
		job.State = StateSucceeded
		job.Progress = 100
		job.ErrorCode = ""
	}

	if rj != nil {
		delete(m.running, job.ID)
		if job.PluginID != "" {
			if n := m.runningByPlugin[job.PluginID] - 1; n <= 0 {
				delete(m.runningByPlugin, job.PluginID)
			} else {
				m.runningByPlugin[job.PluginID] = n
			}
		}
	}
	_ = m.saveLocked(job)
	m.publishLocked(job)
	m.cond.Broadcast()
}

// finishRecurringLocked updates a recurring job after one execution. It never
// marks the job terminal: the next occurrence is computed strictly after now
// so a past-due or long-running job cannot trigger an unbounded catch-up
// loop. Failed occurrences record their error code and increment RetryCount
// (bounded by MaxRetries, reset on success) but still reschedule.
func (m *Manager) finishRecurringLocked(job *Job, now time.Time, ctxErr, handlerErr error) {
	job.State = StateQueued
	job.UpdatedAt = now
	job.Progress = 0
	sched, err := parseSchedule(job.Schedule)
	if err != nil {
		job.State = StateFailed
		job.ErrorCode = errs.Internal
		job.NextRunAt = time.Time{}
		return
	}
	next := sched.Next(now)
	if next.IsZero() {
		job.State = StateFailed
		job.ErrorCode = errs.Internal
		job.NextRunAt = time.Time{}
		return
	}
	job.NextRunAt = next
	switch {
	case ctxErr == context.DeadlineExceeded:
		job.ErrorCode = errs.TaskTimeout
		m.noteRecurringFailureLocked(job)
	case handlerErr != nil:
		code := errs.Internal
		var e *errs.Error
		if errors.As(handlerErr, &e) && e.Code != "" {
			code = e.Code
		}
		job.ErrorCode = code
		m.noteRecurringFailureLocked(job)
	default:
		job.ErrorCode = ""
		job.RetryCount = 0
		job.Progress = 100
	}
}

func (m *Manager) noteRecurringFailureLocked(job *Job) {
	if job.RetryCount < m.opts.MaxRetries {
		job.RetryCount++
	}
}

func callHandler(ctx context.Context, fn Handler, job *Job, rt Runtime) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errs.New(errs.Internal, fmt.Sprintf("handler panic: %v", r))
		}
	}()
	return fn(ctx, job, rt)
}

func (m *Manager) newJobContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(m.baseCtx, m.opts.DefaultTimeout)
	return ctx, cancel
}

func (m *Manager) nextRunnableLocked() int {
	for i, id := range m.queue {
		job := m.jobs[id]
		if job == nil || job.State != StateQueued {
			continue
		}
		if job.PluginID != "" && m.runningByPlugin[job.PluginID] >= m.opts.PerPlugin {
			continue
		}
		return i
	}
	return -1
}

func (m *Manager) removeQueuedLocked(id string) {
	for i, qid := range m.queue {
		if qid == id {
			m.queue = append(m.queue[:i], m.queue[i+1:]...)
			return
		}
	}
}

func (m *Manager) saveLocked(job *Job) error {
	return m.st.Put(Namespace, job.ID, job)
}

func (m *Manager) publishLocked(job *Job) {
	if m.bus == nil {
		return
	}
	m.bus.Publish(TopicJob, cloneJob(job))
}

func (m *Manager) newJobIDLocked() (string, error) {
	for i := 0; i < 16; i++ {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", fmt.Errorf("jobs: generate id: %w", err)
		}
		id := "job-" + hex.EncodeToString(b[:])
		if _, exists := m.jobs[id]; !exists {
			return id, nil
		}
	}
	return "", errs.New(errs.Internal, "无法生成唯一任务 ID")
}

func (m *Manager) logPath(logRef string) string {
	return filepath.Join(m.dir, logRef+".log")
}

func validJobID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	if strings.ContainsAny(id, `/\`) || strings.ContainsRune(id, 0) {
		return false
	}
	return true
}

func cloneJob(j *Job) *Job {
	if j == nil {
		return nil
	}
	c := *j
	if len(j.Args) > 0 {
		c.Args = append(json.RawMessage(nil), j.Args...)
	}
	return &c
}

type jobRuntime struct {
	m   *Manager
	id  string
	ctx context.Context

	mu     sync.Mutex
	file   *os.File
	closed bool
}

func newJobRuntime(m *Manager, id string, ctx context.Context) *jobRuntime {
	return &jobRuntime{m: m, id: id, ctx: ctx}
}

func (rt *jobRuntime) open() {
	f, err := os.OpenFile(rt.m.logPath(rt.id), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_ = f.Chmod(0o600)
	rt.mu.Lock()
	rt.file = f
	rt.mu.Unlock()
}

func (rt *jobRuntime) close() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.closed = true
	if rt.file != nil {
		_ = rt.file.Close()
		rt.file = nil
	}
}

// Progress implements Runtime.
func (rt *jobRuntime) Progress(p int) {
	if p < 0 {
		p = 0
	}
	if p > 100 {
		p = 100
	}
	rt.m.mu.Lock()
	defer rt.m.mu.Unlock()
	job, ok := rt.m.jobs[rt.id]
	if !ok || job.State != StateRunning {
		return
	}
	job.Progress = p
	job.UpdatedAt = time.Now().UTC()
	_ = rt.m.saveLocked(job)
	rt.m.publishLocked(job)
}

// Log implements Runtime. Each call appends one bounded line to the job log
// file. Write errors are ignored because Runtime.Log has no error return.
func (rt *jobRuntime) Log(level, msg string) {
	if level == "" {
		level = "INFO"
	}
	level = strings.ToUpper(strings.TrimSpace(level))
	if level == "" {
		level = "INFO"
	}
	if len(level) > 16 {
		level = level[:16]
	}
	msg = strings.ReplaceAll(msg, "\r", " ")
	msg = strings.ReplaceAll(msg, "\n", " ")
	if len(msg) > maxLogMessage {
		msg = msg[:maxLogMessage]
	}
	line := time.Now().UTC().Format(time.RFC3339Nano) + " " + level + " " + msg + "\n"

	rt.mu.Lock()
	if rt.closed || rt.file == nil {
		rt.mu.Unlock()
		return
	}
	n, _ := rt.file.Write([]byte(line))
	rt.mu.Unlock()

	rt.m.mu.Lock()
	if job, ok := rt.m.jobs[rt.id]; ok {
		job.LogSize += int64(n)
	}
	rt.m.mu.Unlock()
}

// Cancelled implements Runtime.
func (rt *jobRuntime) Cancelled() bool {
	return rt.ctx.Err() != nil
}
