package handler

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	natstest "github.com/nats-io/nats-server/v2/test"

	"github.com/1995parham/cheshmhayash/internal/config"
	"github.com/1995parham/cheshmhayash/internal/history"
	"github.com/1995parham/cheshmhayash/internal/natsx"
)

// jszReply is one server's overview reply with a single stream and
// consumer — the shape internal/history extracts.
func jszReply(server, stream, consumer string, pending, ackPending uint64) string {
	return fmt.Sprintf(
		`{"server":{"name":%q},"data":{"api":{"total":100,"errors":2},"messages":500,"bytes":5000,`+
			`"streams":1,"consumers":1,"account_details":[{"name":"$G","stream_detail":[{`+
			`"name":%q,"created":"2026-01-01T00:00:00Z","state":{"messages":500,"bytes":5000},`+
			`"consumer_detail":[{"name":%q,"created":"2026-01-01T00:00:00Z",`+
			`"num_pending":%d,"num_ack_pending":%d}]}]}]}}`,
		server, stream, consumer, pending, ackPending)
}

// newHistoryFixture serves the mux for cluster "c1" over an embedded
// server (the history routes never touch NATS; the manager only resolves
// cluster names). With withStore, the store is pre-loaded with 10
// samples of a consumer whose backlog grows.
func newHistoryFixture(t *testing.T, withStore bool) http.Handler {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	srv := natstest.RunServer(&opts)
	t.Cleanup(srv.Shutdown)

	mgr, err := natsx.NewManager(t.Context(), []config.NATS{{Name: "c1", URL: srv.ClientURL()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))

	var store *history.Store
	if withStore {
		store = history.New(history.Options{Window: 15 * time.Minute, SamplePeriod: 10 * time.Second}, log)
		// Record relative to now so the samples sit inside the 15-minute
		// window the handlers query with time.Now().
		base := time.Now().Add(-90 * time.Second)
		for i := range 10 {
			data := "[" + jszReply("srv-0", "orders", "billing", uint64(i), uint64(2*i)) + "]"
			store.Record("c1", []byte(data), base.Add(time.Duration(i)*10*time.Second), "")
		}
	}
	mux := Mux(mgr, nil, Options{API: true, History: store}, log, nil)
	return mux
}

func get(t *testing.T, mux http.Handler, path string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	var body map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	return rec.Code, body
}

func TestHistoryReportAndDetails(t *testing.T) {
	mux := newHistoryFixture(t, true)

	code, rep := get(t, mux, "/api/jsm/clusters/c1/history")
	if code != http.StatusOK {
		t.Fatalf("history status = %d, body %v", code, rep)
	}
	growth := rep["top_pending_growth"].([]any)
	if len(growth) != 1 {
		t.Fatalf("top_pending_growth = %v, want 1 entry", growth)
	}
	top := growth[0].(map[string]any)
	if top["consumer"] != "billing" {
		t.Fatalf("top = %v, want billing", top)
	}
	cov := rep["coverage"].(map[string]any)
	if cov["samples"].(float64) != 10 {
		t.Fatalf("coverage = %v, want 10 samples", cov)
	}

	// Consumer detail: pending vs ack-pending trend.
	code, detail := get(t, mux, "/api/jsm/clusters/c1/history/consumers/billing?account=$G&stream=orders")
	if code != http.StatusOK {
		t.Fatalf("consumer detail status = %d", code)
	}
	backlog := detail["backlog"].(map[string]any)
	labels := backlog["labels"].([]any)
	if labels[0] != "num_pending" || labels[1] != "num_ack_pending" {
		t.Fatalf("labels = %v", labels)
	}
	if pts := backlog["points"].([]any); len(pts) != 10 {
		t.Fatalf("points = %d, want 10", len(pts))
	}

	// Stream storage trend.
	code, st := get(t, mux, "/api/jsm/clusters/c1/history/streams/orders?account=$G")
	if code != http.StatusOK {
		t.Fatalf("stream detail status = %d", code)
	}
	storage := st["storage"].(map[string]any)
	if labels := storage["labels"].([]any); labels[0] != "messages" || labels[1] != "bytes" {
		t.Fatalf("storage labels = %v", labels)
	}

	// Server activity with the documented traffic limitation.
	code, servers := get(t, mux, "/api/jsm/clusters/c1/history/servers")
	if code != http.StatusOK {
		t.Fatalf("servers status = %d", code)
	}
	list := servers["servers"].([]any)
	if len(list) != 1 {
		t.Fatalf("servers = %v", list)
	}
	entry := list[0].(map[string]any)
	traffic := entry["traffic"].(map[string]any)
	if traffic["available"] != false {
		t.Fatalf("traffic must be unavailable: %v", traffic)
	}
	if reason, _ := traffic["reason"].(string); reason == "" {
		t.Fatal("traffic unavailability must carry a documented reason")
	}
}

func TestHistoryValidation(t *testing.T) {
	mux := newHistoryFixture(t, true)

	if code, _ := get(t, mux, "/api/jsm/clusters/c1/history/consumers/billing?stream=orders"); code != http.StatusBadRequest {
		t.Fatalf("missing account: status = %d, want 400", code)
	}
	if code, _ := get(t, mux, "/api/jsm/clusters/c1/history/streams/orders?account=$G"); code != http.StatusOK {
		t.Fatalf("stream detail: status = %d", code)
	}
	if code, _ := get(t, mux, "/api/jsm/clusters/c1/history/consumers/ghost?account=$G&stream=orders"); code != http.StatusNotFound {
		t.Fatalf("unknown consumer: status = %d, want 404", code)
	}
	if code, _ := get(t, mux, "/api/jsm/clusters/nope/history"); code != http.StatusNotFound {
		t.Fatalf("unknown cluster: status = %d, want 404", code)
	}
}

func TestHistoryDisabled(t *testing.T) {
	mux := newHistoryFixture(t, false)

	code, body := get(t, mux, "/api/jsm/clusters/c1/history")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("disabled: status = %d, want 503", code)
	}
	if msg, _ := body["message"].(string); !strings.Contains(msg, "disabled") {
		t.Fatalf("message = %v, want it to say disabled", body)
	}
}

// TestHistoryNamesNeedingEscaping covers resource names the route
// patterns must carry without splitting: a "/" in a name (nats-server
// rejects it for streams, but the store and the routes do not depend on
// that) and a consumer name starting with a dash. The SPA percent-encodes
// them; the mux must decode each path segment.
func TestHistoryNamesNeedingEscaping(t *testing.T) {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	store := history.New(history.Options{Window: 15 * time.Minute, SamplePeriod: 10 * time.Second}, log)
	base := time.Now().Add(-20 * time.Second)
	for i := range 3 {
		data := "[" + jszReply("srv-0", "ORDERS/eu", "-weird-name", uint64(i), 0) + "]"
		store.Record("c1", []byte(data), base.Add(time.Duration(i)*10*time.Second), "")
	}

	// The handlers resolve the cluster through the manager, so a manager
	// with cluster "c1" is needed (the history routes never call NATS).
	var mux http.Handler
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	srv := natstest.RunServer(&opts)
	t.Cleanup(srv.Shutdown)
	mgr, err := natsx.NewManager(t.Context(), []config.NATS{{Name: "c1", URL: srv.ClientURL()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	mux = Mux(mgr, nil, Options{API: true, History: store}, log, nil)

	code, st := get(t, mux, "/api/jsm/clusters/c1/history/streams/ORDERS%2Feu?account=$G")
	if code != http.StatusOK {
		t.Fatalf("stream with '/': status = %d, want 200", code)
	}
	if st["stream"] != "ORDERS/eu" {
		t.Fatalf("stream = %v, want ORDERS/eu", st["stream"])
	}
	if pts := st["storage"].(map[string]any)["points"].([]any); len(pts) != 3 {
		t.Fatalf("stream points = %d, want 3", len(pts))
	}

	code, detail := get(t, mux, "/api/jsm/clusters/c1/history/consumers/-weird-name?account=$G&stream=ORDERS%2Feu")
	if code != http.StatusOK {
		t.Fatalf("consumer with a leading dash: status = %d, want 200", code)
	}
	if detail["consumer"] != "-weird-name" || detail["stream"] != "ORDERS/eu" {
		t.Fatalf("detail identity = %v", detail)
	}
	if pts := detail["backlog"].(map[string]any)["points"].([]any); len(pts) != 3 {
		t.Fatalf("consumer points = %d, want 3", len(pts))
	}
}
