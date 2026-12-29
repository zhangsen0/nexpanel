// Package jobs implements the persistent, bounded job queue and scheduler.
//
// Jobs are stored as JSON documents in the storage namespace "core.jobs".
// Each job also has an append-only log file under <JobsDir>/<job-id>.log that
// is read in bounded pages. Workers execute registered handlers with a
// context, enforcing global and per-plugin concurrency limits.
package jobs

import (
	"context"
	"encoding/json"
	"time"
)

// Namespace is the storage namespace used for job persistence.
const Namespace = "core.jobs"

// Defaults and hard limits for queue and worker configuration.
const (
	// DefaultMaxQueue is the default maximum number of queued jobs.
	DefaultMaxQueue = 128
	// DefaultWorkers is the default global worker count.
	DefaultWorkers = 2
	// DefaultPerPlugin is the default per-plugin concurrency limit.
	DefaultPerPlugin = 1
	// DefaultTimeout is the default per-job timeout.
	DefaultTimeout = 30 * time.Minute
	// DefaultMaxRetries is the default number of retries after a retryable
	// failure or an interrupted (RUNNING at crash) job.
	DefaultMaxRetries = 3
	// DefaultScheduleTick is the default interval at which the scheduler
	// checks for due recurring jobs.
	DefaultScheduleTick = 100 * time.Millisecond

	// HardMaxWorkers is the hard upper bound for configured workers.
	HardMaxWorkers = 32
	// HardMaxQueue is the hard upper bound for the queue capacity.
	HardMaxQueue = 100000
	// HardMaxPerPlugin is the hard upper bound for per-plugin concurrency.
	HardMaxPerPlugin = 32
)

// Log paging bounds.
const (
	// DefaultLogPage is the default number of bytes returned by Logs.
	DefaultLogPage int64 = 64 << 10
	// MaxLogPage is the maximum number of bytes returned by a single Logs call.
	MaxLogPage int64 = 1 << 20
	// maxLogMessage bounds a single job log message.
	maxLogMessage = 4 << 10
)

// State is a job lifecycle state. The values match architecture section 11.3.
type State string

// Job states.
const (
	StateQueued              State = "QUEUED"
	StateRunning             State = "RUNNING"
	StateWaitingConfirmation State = "WAITING_CONFIRMATION"
	StateSucceeded           State = "SUCCEEDED"
	StateFailed              State = "FAILED"
	StateCancelled           State = "CANCELLED"
	StateRollingBack         State = "ROLLING_BACK"
	StateRolledBack          State = "ROLLED_BACK"
)

// Terminal reports whether the state is final and the job will not run again.
func (s State) Terminal() bool {
	switch s {
	case StateSucceeded, StateFailed, StateCancelled, StateRolledBack:
		return true
	}
	return false
}

// Job is a persistent task object. Its JSON fields match architecture 11.3
// plus the bounded log metadata and error/retry fields.
type Job struct {
	ID         string          `json:"id"`
	PluginID   string          `json:"plugin_id"`
	UserID     string          `json:"user_id,omitempty"`
	Handler    string          `json:"handler"`
	State      State           `json:"state"`
	Progress   int             `json:"progress"`
	Args       json.RawMessage `json:"args,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
	RequestID  string          `json:"request_id"`
	LogRef     string          `json:"log_ref"`
	LogSize    int64           `json:"log_size"`
	ErrorCode  string          `json:"error_code,omitempty"`
	RetryCount int             `json:"retry_count"`
	// Schedule is the recurring schedule expression for scheduled jobs and is
	// empty for one-off jobs.
	Schedule string `json:"schedule,omitempty"`
	// NextRunAt is the next scheduled occurrence. It is zero for one-off jobs,
	// for a scheduled job that is currently enqueued/running, and for
	// cancelled jobs.
	NextRunAt time.Time `json:"next_run_at,omitzero"`
}

// Handler executes a job. The *Job passed to the handler is a snapshot for
// reading; progress, logs and cancellation are reported through Runtime.
type Handler func(ctx context.Context, job *Job, rt Runtime) error

// Runtime is the per-execution interface exposed to handlers.
type Runtime interface {
	// Progress reports job progress in the range 0..100.
	Progress(int)
	// Log appends one bounded line to the job's log file.
	Log(level, msg string)
	// Cancelled reports whether the job context has been cancelled/timed out.
	Cancelled() bool
}

// Spec describes a job submission.
type Spec struct {
	PluginID  string          `json:"plugin_id,omitempty"`
	UserID    string          `json:"user_id,omitempty"`
	Handler   string          `json:"handler"`
	Args      json.RawMessage `json:"args,omitempty"`
	RequestID string          `json:"request_id,omitempty"`
	// Schedule optionally makes the job recurring. Empty means run once
	// immediately (the historical behavior).
	Schedule string `json:"schedule,omitempty"`
}

// Options controls a Manager.
type Options struct {
	// JobsDir is the directory for per-job log files. Empty uses "jobs".
	JobsDir string
	// MaxQueue is the queue capacity (default 128, hard max HardMaxQueue).
	MaxQueue int
	// Workers is the global worker count (default 2, hard max HardMaxWorkers).
	Workers int
	// PerPlugin is the per-plugin concurrency limit (default 1, hard max
	// HardMaxPerPlugin). Jobs with an empty plugin id are only bounded by the
	// global worker count.
	PerPlugin int
	// DefaultTimeout is the per-job timeout (default DefaultTimeout).
	DefaultTimeout time.Duration
	// MaxRetries bounds retries and restart recovery attempts (default
	// DefaultMaxRetries).
	MaxRetries int
	// ScheduleTick is the scheduler scan interval (default
	// DefaultScheduleTick, minimum 1ms). It does not affect one-off jobs.
	ScheduleTick time.Duration
}

// Resolve fills defaults and clamps hard limits.
func (o Options) Resolve() Options {
	if o.JobsDir == "" {
		o.JobsDir = "jobs"
	}
	if o.MaxQueue <= 0 {
		o.MaxQueue = DefaultMaxQueue
	}
	if o.MaxQueue > HardMaxQueue {
		o.MaxQueue = HardMaxQueue
	}
	if o.Workers <= 0 {
		o.Workers = DefaultWorkers
	}
	if o.Workers > HardMaxWorkers {
		o.Workers = HardMaxWorkers
	}
	if o.PerPlugin <= 0 {
		o.PerPlugin = DefaultPerPlugin
	}
	if o.PerPlugin > HardMaxPerPlugin {
		o.PerPlugin = HardMaxPerPlugin
	}
	if o.DefaultTimeout <= 0 {
		o.DefaultTimeout = DefaultTimeout
	}
	if o.MaxRetries <= 0 {
		o.MaxRetries = DefaultMaxRetries
	}
	if o.ScheduleTick <= 0 {
		o.ScheduleTick = DefaultScheduleTick
	}
	if o.ScheduleTick < time.Millisecond {
		o.ScheduleTick = time.Millisecond
	}
	return o
}
