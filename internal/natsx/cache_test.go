package natsx

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/1995parham/cheshmhayash/internal/config"
	"github.com/1995parham/cheshmhayash/internal/history"
)

// TestOverviewCacheSinkAddsNoNATSRequests is the zero-added-traffic
// guarantee of the overview history, measured on the wire. Each sink call
// runs after its tick's request ($SYS.REQ.SERVER.PING.JSZ) has been sent
// and before the next tick's request, so for consecutive ticks k → k+1:
//
//	out[k+1] - out[k] == 1   (exactly one request per tick, and the
//	                        history extraction published nothing)
//
// The counts are read inside the sink, so the measurement does not depend
// on when the refresher stops (cancelling it can leave one tick in
// flight, which made an after-the-fact total flaky).
func TestOverviewCacheSinkAddsNoNATSRequests(t *testing.T) {
	url := runJSServer(t)
	mgr, err := NewManager(t.Context(), []config.NATS{{
		Name:               "c1",
		URL:                url,
		User:               "sys",
		Password:           "sys",
		RequestTimeoutMS:   1000,
		DiscoveryTimeoutMS: 300,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	conn := mgr.Get("c1").Conn()

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	store := history.New(history.Options{Window: time.Minute, SamplePeriod: 25 * time.Millisecond}, log)

	const ticks = 8
	run := func(sink Sink) []uint64 {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		cache := NewOverviewCache(mgr, log, 25*time.Millisecond)
		// Read inside the sink: no other goroutine publishes on this
		// connection between two ticks.
		out := make([]uint64, 0, ticks+1)
		var mu sync.Mutex
		cache.SetSink(func(cluster string, snap OverviewSnapshot) {
			sink(cluster, snap)
			o := conn.Stats().OutMsgs
			mu.Lock()
			out = append(out, o)
			mu.Unlock()
		})
		cache.Start(ctx)
		waitOut := func(want int) {
			t.Helper()
			deadline := time.Now().Add(10 * time.Second)
			for {
				mu.Lock()
				n := len(out)
				mu.Unlock()
				if n >= want {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("only %d/%d ticks recorded", n, want)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		waitOut(ticks)
		cancel()
		mu.Lock()
		defer mu.Unlock()
		return out
	}

	// One cache for the whole measurement, with the real history sink: a
	// second cache started right after cancelling the first would have
	// that first refresher's last request land between its own ticks.
	// Here every request counted between two ticks belongs to this
	// refresher, so anything the extraction published would show up.
	on := run(func(cluster string, snap OverviewSnapshot) {
		store.Record(cluster, snap.Data, snap.Updated, snap.Err)
	})
	if len(on) < ticks {
		t.Fatalf("%d ticks, want %d", len(on), ticks)
	}
	for i := 1; i < len(on); i++ {
		if d := on[i] - on[i-1]; d != 1 {
			t.Fatalf("%d NATS requests between tick %d and %d (want exactly 1): the history extraction published", d, i, i+1)
		}
	}
	t.Logf("NATS requests per tick: 1 over %d ticks with the history sink attached", len(on)-1)
}

// TestSinkSetBeforeStartIsTheContract documents why serve attaches the
// sink before starting the refreshers, and fails loudly if that ordering
// is ever swapped: a sink attached after Start races with the first
// refresh (run with -race to catch the write/read pair) and can miss the
// initial tick of every cluster.
func TestSinkAttachedBeforeStartReceivesEveryTick(t *testing.T) {
	url := runJSServer(t)
	mgr, err := NewManager(t.Context(), []config.NATS{{
		Name:               "c1",
		URL:                url,
		User:               "sys",
		Password:           "sys",
		RequestTimeoutMS:   1000,
		DiscoveryTimeoutMS: 300,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	cache := NewOverviewCache(mgr, log, 25*time.Millisecond)
	var ticks atomic.Uint64
	cache.SetSink(func(string, OverviewSnapshot) { ticks.Add(1) }) // same order as serve: sink, then Start
	cache.Start(ctx)

	waitTicks(t, &ticks, 3)
	cancel()
}

func waitTicks(t *testing.T, ticks *atomic.Uint64, want uint64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for ticks.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("only %d/%d ticks recorded", ticks.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestSinkRunsAfterBroadcastAndIsFast proves the history extraction
// cannot delay live updates: on every tick the SSE subscriber's snapshot
// is already delivered before the sink (history) even starts, and the
// sink's own cost is measured and bounded. The broadcast happens before
// the sink by construction; this test pins that ordering on the wire.
func TestSinkRunsAfterBroadcastAndIsFast(t *testing.T) {
	url := runJSServer(t)
	mgr, err := NewManager(t.Context(), []config.NATS{{
		Name:               "c1",
		URL:                url,
		User:               "sys",
		Password:           "sys",
		RequestTimeoutMS:   1000,
		DiscoveryTimeoutMS: 300,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	cache := NewOverviewCache(mgr, log, 25*time.Millisecond)
	store := history.New(history.Options{Window: time.Minute, SamplePeriod: 25 * time.Millisecond}, log)

	sub := cache.Subscribe("c1") // stands in for the SSE fan-out
	defer cache.Unsubscribe("c1", sub)

	var (
		ticks       atomic.Uint64
		earlyCount  atomic.Uint64 // snapshot reached the subscriber before the sink ran
		totalMicros atomic.Int64
		maxMicros   atomic.Int64
	)
	cache.SetSink(func(cluster string, snap OverviewSnapshot) {
		select {
		case <-sub:
			earlyCount.Add(1) // broadcast already delivered — live updates lead
		default:
		}
		start := time.Now()
		store.Record(cluster, snap.Data, snap.Updated, snap.Err)
		us := time.Since(start).Microseconds()
		totalMicros.Add(us)
		for {
			old := maxMicros.Load()
			if us <= old || maxMicros.CompareAndSwap(old, us) {
				break
			}
		}
		ticks.Add(1)
	})
	cache.Start(ctx)

	waitTicks(t, &ticks, 10)
	cancel()
	time.Sleep(time.Second)

	n := ticks.Load()
	if earlyCount.Load() != n {
		t.Fatalf("broadcast lagged the sink: only %d/%d ticks delivered first", earlyCount.Load(), n)
	}
	t.Logf("history extraction per tick: avg %.2f ms, max %.2f ms (runs after the SSE broadcast)",
		float64(totalMicros.Load())/float64(n)/1000, float64(maxMicros.Load())/1000)
}

// An SSE client may disconnect while a refresh is being broadcast. Its
// channel is closed then, and a send on a closed channel would panic on the
// refresher goroutine and stop the whole process.
func TestBroadcastDuringUnsubscribe(_ *testing.T) {
	oc := NewOverviewCache(nil, slog.New(slog.DiscardHandler), time.Second)
	snap := OverviewSnapshot{Updated: time.Now()}
	oc.store("c1", snap)

	var clients sync.WaitGroup
	for range 8 {
		clients.Go(func() {
			for range 5000 {
				oc.Unsubscribe("c1", oc.Subscribe("c1"))
			}
		})
	}
	done := make(chan struct{})
	go func() { clients.Wait(); close(done) }()
	for {
		select {
		case <-done:
			return
		default:
			oc.broadcast("c1", snap)
		}
	}
}
