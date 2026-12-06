package scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestAddInvalidSpec(t *testing.T) {
	s := New(nil, nil)

	err := s.Add(Job{Name: "bad", Spec: "not a cron spec", Run: func(context.Context) error { return nil }})
	if err == nil {
		t.Fatal("expected error for invalid cron spec")
	}
}

func TestAddMissingName(t *testing.T) {
	s := New(nil, nil)
	if err := s.Add(Job{Spec: "@every 1s", Run: func(context.Context) error { return nil }}); err == nil {
		t.Fatal("expected error for missing name")
	}
}

func TestAddMissingRun(t *testing.T) {
	s := New(nil, nil)
	if err := s.Add(Job{Name: "x", Spec: "@every 1s"}); err == nil {
		t.Fatal("expected error for missing Run")
	}
}

// Specs are read in UTC unless the caller passes a zone, so a schedule does
// not move with the host's local time zone.
func TestLocation(t *testing.T) {
	if got := New(nil, nil).cron.Location(); got != time.UTC {
		t.Errorf("default location = %v, want UTC", got)
	}

	tehran := time.FixedZone("Asia/Tehran", 3*60*60+30*60)
	if got := New(nil, tehran).cron.Location(); got != tehran {
		t.Errorf("location = %v, want %v", got, tehran)
	}
}

// TestJobFires uses the @every descriptor with a sub-second interval so we
// can verify the wiring without sleeping for minutes.
func TestJobFires(t *testing.T) {
	fired := make(chan struct{}, 1)

	s := New(nil, nil)
	if err := s.Add(Job{
		Name: "tick",
		Spec: "@every 200ms",
		Run: func(context.Context) error {
			select {
			case fired <- struct{}{}:
			default:
			}

			return nil
		},
	}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	s.Start()
	defer s.Stop(context.Background())

	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("job did not fire within 2s")
	}
}

// A run that is still going when the next tick comes is skipped, so a slow
// scan never runs twice at once against the same cluster.
func TestSkipIfStillRunning(t *testing.T) {
	var (
		running atomic.Int32
		maxSeen atomic.Int32
		runs    atomic.Int32
	)

	release := make(chan struct{})

	s := New(nil, nil)
	if err := s.Add(Job{
		Name: "slow",
		Spec: "@every 1s",
		Run: func(ctx context.Context) error {
			runs.Add(1)

			n := running.Add(1)
			defer running.Add(-1)

			if n > maxSeen.Load() {
				maxSeen.Store(n)
			}

			select {
			case <-release:
			case <-ctx.Done():
			}

			return nil
		},
	}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	s.Start()

	// Three ticks pass while the first run blocks.
	time.Sleep(3500 * time.Millisecond)
	close(release)
	s.Stop(context.Background())

	if got := maxSeen.Load(); got != 1 {
		t.Errorf("max concurrent runs = %d, want 1", got)
	}

	if got := runs.Load(); got != 1 {
		t.Errorf("runs = %d, want 1 (later ticks skipped while the first was running)", got)
	}
}

// Stop cancels the context a running job received once the stop deadline
// passes, so a stuck job does not outlive shutdown unnoticed.
func TestStopCancelsRunningJob(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan struct{})

	s := New(nil, nil)
	if err := s.Add(Job{
		Name: "stuck",
		Spec: "@every 100ms",
		Run: func(ctx context.Context) error {
			select {
			case started <- struct{}{}:
			default:
				return nil
			}

			<-ctx.Done()
			close(cancelled)

			return ctx.Err()
		},
	}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	s.Start()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("job did not start within 2s")
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	s.Stop(stopCtx)

	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("running job's context was not cancelled by Stop")
	}
}
