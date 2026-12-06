package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/config"
	"github.com/1995parham/cheshmhayash/internal/natsx"
	"github.com/1995parham/cheshmhayash/internal/ops/protect"
)

// newDeleteFixture starts a JetStream server with a stream "rides" holding a
// consumer "declared" (protect.DefaultMetadataKey set) and a consumer
// "orphan" (no metadata). It returns the API handler and a JetStream context
// to check what is left.
func newDeleteFixture(t *testing.T) (http.Handler, nats.JetStreamContext) {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	ns := natstest.RunServer(&opts)
	t.Cleanup(ns.Shutdown)

	nc, err := nats.Connect(ns.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "rides", Subjects: []string{"rides.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	for name, meta := range map[string]map[string]string{
		"declared": {protect.DefaultMetadataKey: "nack"},
		"orphan":   nil,
	} {
		if _, err := js.AddConsumer("rides", &nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy, Metadata: meta}); err != nil {
			t.Fatal(err)
		}
	}

	mgr, err := natsx.NewManager(t.Context(), []config.NATS{{Name: "local", URL: ns.ClientURL()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	return Mux(mgr, nil, Options{API: true}, slog.New(slog.DiscardHandler), nil), js
}

func deleteConsumer(t *testing.T, h http.Handler, consumer, query string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete,
		"/api/jsm/clusters/local/streams/rides/consumers/"+consumer+query, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return rec.Code, body
}

func consumerExists(t *testing.T, js nats.JetStreamContext, name string) bool {
	t.Helper()
	_, err := js.ConsumerInfo("rides", name)
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return false
	}
	if err != nil {
		t.Fatalf("consumer info %s: %v", name, err)
	}
	return true
}

func TestDeleteConsumerRefusesProtected(t *testing.T) {
	h, js := newDeleteFixture(t)

	code, body := deleteConsumer(t, h, "declared", "?confirm=true")
	if code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body %v)", code, body)
	}
	msg, _ := body["message"].(string)
	if !strings.Contains(msg, "metadata cheshmhayash.io/managed=nack") {
		t.Errorf("message = %q, want the protect reason", msg)
	}
	if !consumerExists(t, js, "declared") {
		t.Fatal("protected consumer was deleted")
	}
}

func TestDeleteConsumerDeletesUnprotected(t *testing.T) {
	h, js := newDeleteFixture(t)

	code, body := deleteConsumer(t, h, "orphan", "?confirm=true")
	if code != http.StatusOK || body["success"] != true {
		t.Fatalf("status = %d, body %v; want 200 and success", code, body)
	}
	if consumerExists(t, js, "orphan") {
		t.Fatal("unprotected consumer survived")
	}
}

func TestDeleteConsumerNeedsConfirm(t *testing.T) {
	h, js := newDeleteFixture(t)

	if code, _ := deleteConsumer(t, h, "orphan", ""); code != http.StatusPreconditionRequired {
		t.Fatalf("status = %d, want 428", code)
	}
	if !consumerExists(t, js, "orphan") {
		t.Fatal("consumer deleted without confirm")
	}
}

func TestDeleteConsumerMissingPassesThroughAPIError(t *testing.T) {
	h, _ := newDeleteFixture(t)

	code, body := deleteConsumer(t, h, "ghost", "?confirm=true")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want the JetStream reply passed through (body %v)", code, body)
	}
	apiErr, _ := body["error"].(map[string]any)
	if apiErr == nil || apiErr["err_code"] != float64(nats.JSErrCodeConsumerNotFound) {
		t.Fatalf("body = %v, want the consumer-not-found API error", body)
	}
}
