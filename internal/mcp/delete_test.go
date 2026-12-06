package mcp

import (
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/config"
	"github.com/1995parham/cheshmhayash/internal/natsx"
	"github.com/1995parham/cheshmhayash/internal/ops/protect"
)

func TestConsumerDeleteAppliesProtect(t *testing.T) {
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	ns := natstest.RunServer(&opts)
	defer ns.Shutdown()

	nc, err := nats.Connect(ns.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "rides", Subjects: []string{"rides.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	for name, meta := range map[string]map[string]string{
		"declared": {protect.DefaultMetadataKey: "true"},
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
	defer mgr.Close()
	srv := NewServer(mgr, slog.New(slog.DiscardHandler), true)

	call := func(consumer string) (string, error) {
		return toolConsumerDelete(t.Context(), srv, json.RawMessage(
			`{"cluster":"local","stream":"rides","consumer":"`+consumer+`","confirm":true}`))
	}

	if _, err := call("declared"); err == nil || !strings.Contains(err.Error(), "metadata cheshmhayash.io/managed=true") {
		t.Fatalf("delete of a protected consumer: err = %v, want the protect reason", err)
	}
	if _, err := js.ConsumerInfo("rides", "declared"); err != nil {
		t.Fatalf("protected consumer is gone: %v", err)
	}

	if _, err := call("orphan"); err != nil {
		t.Fatalf("delete of an unprotected consumer: %v", err)
	}
	if _, err := js.ConsumerInfo("rides", "orphan"); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("unprotected consumer survived: %v", err)
	}

	if _, err := call("ghost"); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("delete of a missing consumer: err = %v, want ErrConsumerNotFound", err)
	}
}
