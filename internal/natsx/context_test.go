package natsx

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/config"
	"github.com/1995parham/cheshmhayash/internal/metrics"
)

// silentSubject has a subscriber that never answers, so a request on it
// waits for its whole window instead of failing with no responders.
const silentSubject = "test.silent"

// newSysCluster connects to the embedded server as the system user with
// the given timeouts, and subscribes a silent responder.
func newSysCluster(t *testing.T, request, discovery time.Duration) *Cluster {
	t.Helper()
	url := runJSServer(t)
	silent := connectSys(t, url)
	if _, err := silent.Subscribe(silentSubject, func(*nats.Msg) {}); err != nil {
		t.Fatal(err)
	}
	if err := silent.Flush(); err != nil {
		t.Fatal(err)
	}
	c, err := Connect(t.Context(), config.NATS{
		Name:               "c1",
		URL:                url,
		User:               "sys",
		Password:           "sys",
		RequestTimeoutMS:   int(request.Milliseconds()),
		DiscoveryTimeoutMS: int(discovery.Milliseconds()),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestRequestJSONEndsWithContext(t *testing.T) {
	c := newSysCluster(t, 10*time.Second, 10*time.Second)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.requestJSON(ctx, silentSubject, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the caller's context.DeadlineExceeded", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("request took %s; the caller's context did not end it", d)
	}
}

func TestRequestJSONTimeoutIsNATSTimeout(t *testing.T) {
	c := newSysCluster(t, 100*time.Millisecond, time.Second)

	start := time.Now()
	_, err := c.requestJSON(t.Context(), silentSubject, nil)
	if !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("err = %v, want nats.ErrTimeout so handlers answer 504", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("request took %s; the request timeout is not an upper bound", d)
	}
}

func TestDiscoverEndsWithContext(t *testing.T) {
	c := newSysCluster(t, time.Second, 10*time.Second)

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	_, err := c.Ping(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("discover took %s; the caller's context did not end it", d)
	}
}

func TestDiscoverCollectsUntilWindow(t *testing.T) {
	c := newSysCluster(t, time.Second, 300*time.Millisecond)

	replies, err := c.Ping(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(replies) != 1 {
		t.Fatalf("got %d PING replies, want 1", len(replies))
	}
}

func TestManagerNamesSorted(t *testing.T) {
	m := &Manager{clusters: map[string]*Cluster{"zeta": nil, "alpha": nil, "mid": nil}}
	if got, want := m.Names(), []string{"alpha", "mid", "zeta"}; !slices.Equal(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
}

func TestOverviewCacheStopJoinsRefreshers(t *testing.T) {
	c := newSysCluster(t, time.Second, 100*time.Millisecond)
	mgr := &Manager{clusters: map[string]*Cluster{"c1": c}}
	m := metrics.New("test")

	cache := NewOverviewCache(mgr, slog.New(slog.DiscardHandler), 20*time.Millisecond)
	cache.SetMetrics(m)
	cache.Start(t.Context())
	ch := cache.Subscribe("c1")
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("no overview refresh")
	}

	stopped := make(chan struct{})
	go func() { cache.Stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return")
	}
	// Stop returned, so the refresher has closed its subscribers.
	// Drain what was buffered before the close.
	for range ch {
	}
	cache.Stop() // a second Stop is a no-op

	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	var count uint64
	for _, f := range families {
		if f.GetName() == "cheshmhayash_overview_refresh_duration_seconds" {
			count = f.GetMetric()[0].GetHistogram().GetSampleCount()
		}
	}
	if count == 0 {
		t.Fatal("refresh duration not recorded")
	}
}

func TestOverviewCacheStopWithoutStart(_ *testing.T) {
	cache := NewOverviewCache(&Manager{}, slog.New(slog.DiscardHandler), time.Second)
	cache.Stop()
}
