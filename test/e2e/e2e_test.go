//go:build e2e

// Package e2e boots the full local stack for browser end-to-end tests:
// an embedded NATS server with JetStream and a deterministic,
// time-varying workload (growing backlogs, a late-acking consumer,
// resource churn and one recreated consumer), the real serve pipeline
// (overview cache + history + HTTP handlers + built SPA), and then runs
// the Playwright suite in frontend/e2e against it. Everything is local —
// no production NATS, no auth, no external services.
//
// Run with:
//
//	go test -tags e2e ./test/e2e -timeout 10m
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/config"
	"github.com/1995parham/cheshmhayash/internal/handler"
	"github.com/1995parham/cheshmhayash/internal/history"
	"github.com/1995parham/cheshmhayash/internal/natsx"
)

func TestBrowserE2E(t *testing.T) {
	srvURL := startNATS(t)
	workload(t.Context(), t, srvURL)

	base := startDashboard(t, srvURL)
	waitHistory(t, base)

	runPlaywright(t, base)
}

// startNATS runs an embedded NATS server with JetStream and two users:
// app (the workload) and sys (cheshmhayash's $SYS access).
func startNATS(t *testing.T) string {
	t.Helper()
	cfg := fmt.Sprintf(`
listen: 127.0.0.1:-1
server_name: e2e-node-1
jetstream {
  store_dir: %q
}
accounts: {
  APP: {
    users: [{ user: app, password: app }]
    jetstream: enabled
  }
  SYS: {
    users: [{ user: sys, password: sys }]
  }
}
system_account: SYS
`, t.TempDir())
	path := filepath.Join(t.TempDir(), "nats.conf")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := server.ProcessConfigFile(path)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded nats-server not ready")
	}
	t.Cleanup(srv.Shutdown)
	return srv.ClientURL()
}

// workload creates the streams/consumers and keeps them evolving
// deterministically (fixed rates, sequential payloads) until the test
// ends:
//
//   - orders: 6 msgs/s; consumer "billing" never fetches (pending grows),
//     consumer "slow" fetches but acks late (ack-pending grows),
//     consumer "draining" fetches and acks (flat).
//   - audit: 2 msgs/s; consumer "audit-reader" is deleted and recreated
//     once mid-run (an incarnation reset).
//   - tmp-N consumers are created and deleted continuously (churn).
func workload(ctx context.Context, t *testing.T, url string) {
	t.Helper()
	nc, err := nats.Connect(url, nats.UserInfo("app", "app"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}

	for _, sc := range []*nats.StreamConfig{
		{Name: "orders", Subjects: []string{"orders.>"}},
		{Name: "audit", Subjects: []string{"audit.>"}},
	} {
		if _, err := js.AddStream(sc); err != nil {
			t.Fatalf("add stream %s: %v", sc.Name, err)
		}
	}
	for _, cc := range []struct {
		stream  string
		durable string
		ackWait time.Duration
	}{
		{"orders", "billing", time.Hour},
		{"orders", "slow", time.Hour},
		{"orders", "draining", time.Minute},
		{"audit", "audit-reader", time.Hour},
	} {
		if _, err := js.AddConsumer(cc.stream, &nats.ConsumerConfig{
			Durable: cc.durable, AckPolicy: nats.AckExplicitPolicy, AckWait: cc.ackWait,
		}); err != nil {
			t.Fatalf("add consumer %s: %v", cc.durable, err)
		}
	}

	// Publishers: fixed rates, sequential payloads.
	go func() {
		var seq atomic.Uint64
		for ctx.Err() == nil {
			n := seq.Add(1)
			_ = nc.Publish(fmt.Sprintf("orders.msg.%d", n), []byte(fmt.Sprintf("order-%d", n)))
			if n%3 == 0 {
				_ = nc.Publish(fmt.Sprintf("audit.entry.%d", n), []byte(fmt.Sprintf("audit-%d", n)))
			}
			time.Sleep(165 * time.Millisecond) // ~6 orders/s, ~2 audit/s
		}
	}()

	// draining: keeps up, acks immediately.
	go pullLoop(ctx, js, "orders", "draining", 0)
	// slow: fetches one message per second but acks only after 45s, so
	// num_ack_pending grows throughout the run.
	go pullLoop(ctx, js, "orders", "slow", 45*time.Second)

	// Churn: a new short-lived consumer every 2s.
	go func() {
		for i := 0; ctx.Err() == nil; i++ {
			name := fmt.Sprintf("tmp-%d", i)
			_, _ = js.AddConsumer("orders", &nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy})
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
			_ = js.DeleteConsumer("orders", name)
		}
	}()

	// One incarnation reset mid-run: recreate audit-reader after a gap.
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Second):
		}
		_ = js.DeleteConsumer("audit", "audit-reader")
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		_, _ = js.AddConsumer("audit", &nats.ConsumerConfig{
			Durable: "audit-reader", AckPolicy: nats.AckExplicitPolicy, AckWait: time.Hour,
		})
	}()
}

// pullLoop fetches one message per second for the consumer and acks
// after ackDelay (0 = immediately).
func pullLoop(ctx context.Context, js nats.JetStreamContext, stream, durable string, ackDelay time.Duration) {
	sub, err := js.PullSubscribe(fmt.Sprintf("%s.>", stream), durable, nats.Bind(stream, durable))
	if err != nil {
		return
	}
	for ctx.Err() == nil {
		msgs, err := sub.Fetch(1, nats.MaxWait(400*time.Millisecond))
		if err != nil {
			continue
		}
		for _, m := range msgs {
			go func() {
				if ackDelay > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(ackDelay):
					}
				}
				_ = m.Ack()
			}()
		}
		time.Sleep(time.Second)
	}
}

// startDashboard runs the real serve pipeline over the embedded NATS:
// manager + overview cache + history store + handlers + built SPA.
func startDashboard(t *testing.T, natsURL string) string {
	t.Helper()
	dist, err := filepath.Abs("../../frontend/dist")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dist, "index.html")); err != nil {
		t.Log("frontend/dist missing — running npm run build")
		cmd := exec.Command("npm", "run", "build")
		cmd.Dir = filepath.Join(dist, "..")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("npm run build: %v\n%s", err, out)
		}
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	mgr, err := natsx.NewManager(t.Context(), []config.NATS{{
		Name:               "e2e",
		URL:                natsURL,
		User:               "sys",
		Password:           "sys",
		RequestTimeoutMS:   1000,
		DiscoveryTimeoutMS: 300,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)

	const period = 2 * time.Second
	cache := natsx.NewOverviewCache(mgr, log, period)
	store := history.New(history.Options{Window: 15 * time.Minute, SamplePeriod: period}, log)
	cache.SetSink(func(cluster string, snap natsx.OverviewSnapshot) {
		store.Record(cluster, snap.Data, snap.Updated, snap.Err)
	})
	cache.Start(t.Context())

	mux := handler.Mux(mgr, cache, handler.Options{API: true, StaticDir: dist, History: store}, log, nil)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts.URL
}

// waitHistory blocks until the history has ranked growth entries, which
// needs ~30s of samples (the store's minimum growth span), so the
// browser tests see populated trend views — honest coverage, no false
// zeros.
func waitHistory(t *testing.T, base string) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/api/jsm/clusters/e2e/history", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var rep struct {
					TopGrowth []json.RawMessage `json:"top_pending_growth"`
				}
				if json.Unmarshal(body, &rep) == nil && len(rep.TopGrowth) > 0 {
					return
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatal("history growth ranking never warmed up")
}

// runPlaywright executes the Playwright suite in frontend/e2e against
// the harness URL.
func runPlaywright(t *testing.T, base string) {
	t.Helper()
	frontend, err := filepath.Abs("../../frontend")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("npx", "playwright", "test", "-c", "e2e")
	cmd.Dir = frontend
	cmd.Env = append(os.Environ(), "CHESHMHAYASH_E2E_BASE_URL="+base)
	out, err := cmd.CombinedOutput()
	t.Logf("playwright output:\n%s", out)
	if err != nil {
		t.Fatalf("playwright failed: %v", err)
	}
}
