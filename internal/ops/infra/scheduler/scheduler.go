// Package scheduler wraps robfig/cron/v3 with the cheshmhayash job shape.
//
// A Job carries the name (for logs), the cron spec, and a Run function
// that takes a context. Cron spec parsing and the clock delegate to
// upstream; the wrapper adds three things: every run gets a context that
// Stop cancels, a job that is still running when its next tick comes is
// skipped rather than run twice, and specs are read in an explicit time
// zone (UTC unless the caller passes another).
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/robfig/cron/v3"
)

// Job is one scheduled task. Run is called every time the cron Spec fires;
// errors are logged via the Scheduler's logger but do not cancel the
// schedule. Run must return when its context is cancelled.
type Job struct {
	Name string
	Spec string
	Run  func(context.Context) error
}

// Scheduler runs Jobs on a shared cron clock.
type Scheduler struct {
	cron   *cron.Cron
	log    *slog.Logger
	ctx    context.Context //nolint:containedctx // root of every job run; Stop cancels it
	cancel context.CancelFunc
}

// New constructs a Scheduler. Cron specs use the standard 5-field syntax
// (minute hour dom month dow); descriptors like @daily are also accepted.
// Specs are read in loc; a nil loc means UTC. A nil logger discards logs.
func New(logger *slog.Logger, loc *time.Location) *Scheduler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	if loc == nil {
		loc = time.UTC
	}

	cl := cronLogger{log: logger}
	ctx, cancel := context.WithCancel(context.Background())

	return &Scheduler{
		cron: cron.New(
			cron.WithLocation(loc),
			cron.WithLogger(cl),
			cron.WithChain(cron.Recover(cl), cron.SkipIfStillRunning(cl)),
		),
		log:    logger,
		ctx:    ctx,
		cancel: cancel,
	}
}

// Add registers a Job. The cron spec is validated immediately; an invalid
// spec returns an error and the Job is not added.
func (s *Scheduler) Add(j Job) error {
	if j.Name == "" {
		return errors.New("scheduler: job name is required")
	}

	if j.Run == nil {
		return errors.New("scheduler: job Run is required")
	}

	_, err := s.cron.AddFunc(j.Spec, s.wrap(j))
	if err != nil {
		return fmt.Errorf("schedule %s: %w", j.Name, err)
	}

	return nil
}

func (s *Scheduler) wrap(j Job) func() {
	return func() {
		if err := j.Run(s.ctx); err != nil {
			s.log.Error("job failed", "job", j.Name, "error", err)
		}
	}
}

// Start begins ticking. Non-blocking; jobs run in their own goroutines.
func (s *Scheduler) Start() { s.cron.Start() }

// Stop stops the clock and lets in-flight jobs finish until ctx ends; then
// it cancels the context every job run received, so a job still running
// gives up. Stop returns once the jobs finished or ctx ended, whichever
// comes first.
func (s *Scheduler) Stop(ctx context.Context) {
	defer s.cancel()

	select {
	case <-s.cron.Stop().Done():
	case <-ctx.Done():
	}
}

// cronLogger sends robfig/cron's own messages (skipped runs, recovered
// panics) to slog.
type cronLogger struct {
	log *slog.Logger
}

func (l cronLogger) Info(msg string, keysAndValues ...any) {
	l.log.Info("cron: "+msg, keysAndValues...)
}

func (l cronLogger) Error(err error, msg string, keysAndValues ...any) {
	l.log.Error("cron: "+msg, append(keysAndValues, "error", err)...)
}
