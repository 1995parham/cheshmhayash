package notify

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/1995parham/cheshmhayash/internal/metrics"
)

// fakeProvider records what it is sent. When block is set, every Send
// waits for it to close or for its context to end.
type fakeProvider struct {
	name  string
	block chan struct{}
	fail  bool

	mu   sync.Mutex
	got  []Notification
	errs []error
}

func (p *fakeProvider) Name() string { return p.name }

func (p *fakeProvider) Send(ctx context.Context, n Notification) error {
	var err error
	if p.block != nil {
		select {
		case <-p.block:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	if err == nil && p.fail {
		err = errors.New("webhook refused")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.errs = append(p.errs, err)
		return err
	}
	p.got = append(p.got, n)
	return nil
}

func (p *fakeProvider) counts() (sent, failed int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.got), len(p.errs)
}

// counter reads one labelled counter from the registry.
func counter(t *testing.T, m *metrics.Metrics, name, provider string) float64 {
	t.Helper()
	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, metric := range f.GetMetric() {
			for _, l := range metric.GetLabel() {
				if l.GetName() == "provider" && l.GetValue() == provider {
					return metric.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func TestManagerSendsInOrderAndCounts(t *testing.T) {
	ok := &fakeProvider{name: "slack"}
	bad := &fakeProvider{name: "matrix", fail: true}
	m := metrics.New("test")
	mgr := newManager(t.Context(), slog.New(slog.DiscardHandler), []Provider{ok, bad}, 8, m)

	for _, title := range []string{"a", "b", "c"} {
		mgr.enqueue(Notification{Cluster: "c1", Title: title})
	}
	mgr.Close()

	if sent, _ := ok.counts(); sent != 3 {
		t.Fatalf("slack got %d notifications, want 3", sent)
	}
	for i, title := range []string{"a", "b", "c"} {
		if ok.got[i].Title != title {
			t.Fatalf("slack got %q at %d, want %q: one worker sends in order", ok.got[i].Title, i, title)
		}
	}
	if got := counter(t, m, "cheshmhayash_notify_sent_total", "slack"); got != 3 {
		t.Fatalf("sent_total{slack} = %v, want 3", got)
	}
	if got := counter(t, m, "cheshmhayash_notify_failed_total", "matrix"); got != 3 {
		t.Fatalf("failed_total{matrix} = %v, want 3", got)
	}
}

func TestManagerDropsWhenQueueFull(t *testing.T) {
	p := &fakeProvider{name: "slack", block: make(chan struct{})}
	m := metrics.New("test")
	mgr := newManager(t.Context(), slog.New(slog.DiscardHandler), []Provider{p}, 2, m)

	// The worker takes the first one and blocks in Send; two fill the
	// queue; the rest are dropped without blocking the caller.
	done := make(chan struct{})
	go func() {
		for range 10 {
			mgr.enqueue(Notification{Title: "x"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("enqueue blocked on a full queue")
	}
	dropped := counter(t, m, "cheshmhayash_notify_dropped_total", "slack")
	if dropped < 7 || dropped > 8 {
		t.Fatalf("dropped_total = %v, want 7 or 8 of 10 with a queue of 2", dropped)
	}

	close(p.block)
	mgr.Close()
	sent, _ := p.counts()
	if float64(sent)+dropped != 10 {
		t.Fatalf("sent %d + dropped %v != 10", sent, dropped)
	}
}

func TestManagerCloseWaitsForInFlight(t *testing.T) {
	p := &fakeProvider{name: "slack", block: make(chan struct{})}
	mgr := newManager(t.Context(), slog.New(slog.DiscardHandler), []Provider{p}, 4, nil)
	mgr.enqueue(Notification{Title: "x"})

	time.AfterFunc(100*time.Millisecond, func() { close(p.block) })
	mgr.Close()
	if sent, failed := p.counts(); sent != 1 || failed != 0 {
		t.Fatalf("sent %d, failed %d: Close must let the in-flight send finish", sent, failed)
	}
	mgr.enqueue(Notification{Title: "late"}) // after Close: ignored, no panic
	mgr.Close()                              // a second Close is a no-op
}

func TestManagerCloseCancelsAfterDeadline(t *testing.T) {
	p := &fakeProvider{name: "slack", block: make(chan struct{})}
	mgr := newManager(t.Context(), slog.New(slog.DiscardHandler), []Provider{p}, 4, nil)
	mgr.closeTimeout = 100 * time.Millisecond
	mgr.enqueue(Notification{Title: "x"})
	mgr.enqueue(Notification{Title: "y"})

	start := time.Now()
	mgr.Close()
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Close took %s with a 100ms deadline", d)
	}
	if sent, failed := p.counts(); sent != 0 || failed != 2 {
		t.Fatalf("sent %d, failed %d: both sends must be cancelled", sent, failed)
	}
}

func TestManagerOutlivesServerContext(t *testing.T) {
	// The server's context ends at SIGTERM, before Close runs: the queued
	// send must still go out.
	p := &fakeProvider{name: "slack", block: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	mgr := newManager(ctx, slog.New(slog.DiscardHandler), []Provider{p}, 4, nil)
	mgr.enqueue(Notification{Title: "x"})
	cancel()

	time.AfterFunc(50*time.Millisecond, func() { close(p.block) })
	mgr.Close()
	if sent, _ := p.counts(); sent != 1 {
		t.Fatalf("sent %d, want 1", sent)
	}
}
