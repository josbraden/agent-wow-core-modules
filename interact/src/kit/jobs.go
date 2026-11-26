// Code synced from shared/src/kit by scripts/sync.sh. DO NOT EDIT.

package kit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	kitv1 "agentwow-core/interact/src/api/kitv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Job states.
const (
	StateRunning   = "running"
	StateSucceeded = "succeeded"
	StateFailed    = "failed"
	StateCanceled  = "canceled"
)

// CancelError ends a job in the canceled state with a reason.
type CancelError struct{ Reason string }

func (e CancelError) Error() string { return e.Reason }

// Canceled returns a CancelError.
func Canceled(reason string) error { return CancelError{Reason: reason} }

// Job is one long-running action. Agent-wow calls time out after 30 s, so
// actions that take longer run as jobs that agents poll or wait on.
type Job struct {
	id, kind string
	cancel   context.CancelCauseFunc
	done     chan struct{}

	mu                 sync.Mutex
	state, detail, err string
	result             map[string]string
	started, ended     time.Time
}

func (j *Job) ID() string            { return j.id }
func (j *Job) Done() <-chan struct{} { return j.done }
func (j *Job) Cancel(reason string)  { j.cancel(Canceled(reason)) }

// SetDetail records a progress note.
func (j *Job) SetDetail(format string, args ...any) {
	s := fmt.Sprintf(format, args...)
	j.mu.Lock()
	j.detail = s
	j.mu.Unlock()
}

// SetResult records one result value.
func (j *Job) SetResult(key, value string) {
	j.mu.Lock()
	if j.result == nil {
		j.result = map[string]string{}
	}
	j.result[key] = value
	j.mu.Unlock()
}

// State returns the job state.
func (j *Job) State() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state
}

// Proto snapshots the job.
func (j *Job) Proto() *kitv1.Job {
	j.mu.Lock()
	defer j.mu.Unlock()
	p := &kitv1.Job{Id: j.id, Kind: j.kind, State: j.state, Detail: j.detail, Error: j.err,
		StartedUnixMs: uint64(j.started.UnixMilli()), Result: maps.Clone(j.result)}
	if !j.ended.IsZero() {
		p.EndedUnixMs = uint64(j.ended.UnixMilli())
	}
	return p
}

// Wait blocks until the job ends, the timeout passes, or ctx ends.
func (j *Job) Wait(ctx context.Context, timeout time.Duration) {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-j.done:
	case <-t.C:
	case <-ctx.Done():
	}
}

func (j *Job) finish(ctx context.Context, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ended = time.Now()
	var ce CancelError
	switch {
	case err == nil:
		j.state = StateSucceeded
	case errors.As(err, &ce):
		j.state, j.err = StateCanceled, ce.Reason
	case ctx.Err() != nil:
		j.state, j.err = StateCanceled, context.Cause(ctx).Error()
	default:
		j.state, j.err = StateFailed, err.Error()
	}
	close(j.done)
}

// Jobs runs at most one job at a time; starting one cancels the previous.
type Jobs struct {
	base   context.Context
	prefix string
	mu     sync.Mutex
	seq    uint64
	cur    *Job
	recent []*Job
	wg     sync.WaitGroup
}

const keepJobs = 32

// NewJobs returns a job runner whose jobs end when base ends.
func NewJobs(base context.Context, prefix string) *Jobs { return &Jobs{base: base, prefix: prefix} }

// Start cancels the running job and runs fn in a new goroutine.
func (s *Jobs) Start(kind string, fn func(ctx context.Context, job *Job) error) *Job {
	ctx, cancel := context.WithCancelCause(s.base)
	s.mu.Lock()
	if s.cur != nil {
		s.cur.cancel(Canceled("superseded by " + kind))
	}
	s.seq++
	j := &Job{id: fmt.Sprintf("%s-%d", s.prefix, s.seq), kind: kind, cancel: cancel, done: make(chan struct{}),
		state: StateRunning, started: time.Now()}
	s.cur = j
	s.recent = append(s.recent, j)
	if len(s.recent) > keepJobs {
		s.recent = append([]*Job(nil), s.recent[len(s.recent)-keepJobs:]...)
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		j.finish(ctx, run(ctx, j, fn))
		cancel(nil)
		s.mu.Lock()
		if s.cur == j {
			s.cur = nil
		}
		s.mu.Unlock()
	}()
	return j
}

func run(ctx context.Context, j *Job, fn func(context.Context, *Job) error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("job panicked: %v", r)
		}
	}()
	return fn(ctx, j)
}

// Lookup returns the job with id; an empty id means the running job, else the latest.
func (s *Jobs) Lookup(id string) *Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" {
		if s.cur != nil {
			return s.cur
		}
		if n := len(s.recent); n > 0 {
			return s.recent[n-1]
		}
		return nil
	}
	for i := len(s.recent) - 1; i >= 0; i-- {
		if s.recent[i].id == id {
			return s.recent[i]
		}
	}
	return nil
}

// Current returns the running job, or nil.
func (s *Jobs) Current() *Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// CancelCurrent cancels the running job, if any.
func (s *Jobs) CancelCurrent(reason string) {
	if j := s.Current(); j != nil {
		j.Cancel(reason)
	}
}

// Drain cancels the running job and waits up to timeout for job goroutines.
func (s *Jobs) Drain(reason string, timeout time.Duration) {
	s.CancelCurrent(reason)
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

var errNoJob = status.Error(codes.NotFound, "no such job")

// GetRPC implements the standard job method.
func (s *Jobs) GetRPC(req *kitv1.JobRequest) (*kitv1.Job, error) {
	if j := s.Lookup(req.GetId()); j != nil {
		return j.Proto(), nil
	}
	return nil, errNoJob
}

// WaitRPC implements the standard wait method.
func (s *Jobs) WaitRPC(ctx context.Context, req *kitv1.WaitRequest) (*kitv1.Job, error) {
	j := s.Lookup(req.GetId())
	if j == nil {
		return nil, errNoJob
	}
	j.Wait(ctx, Millis(req.GetTimeoutMs(), 10*time.Second, 25*time.Second))
	return j.Proto(), nil
}

// CancelRPC implements the standard cancel method.
func (s *Jobs) CancelRPC(ctx context.Context, req *kitv1.JobRequest) (*kitv1.Job, error) {
	j := s.Lookup(req.GetId())
	if j == nil {
		return nil, errNoJob
	}
	j.Cancel("canceled by request")
	j.Wait(ctx, 2*time.Second)
	return j.Proto(), nil
}
