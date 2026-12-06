package natsx

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// runJSServer starts an embedded NATS server with JetStream and an explicit
// system account, so $SYS.REQ.SERVER.PING.JSZ answers like production. It
// returns the server URL. APP and SYS users both have known credentials.
func runJSServer(t *testing.T) string {
	t.Helper()
	cfg := fmt.Sprintf(`
listen: 127.0.0.1:-1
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
		t.Fatalf("process config: %v", err)
	}
	srv, err := server.NewServer(opts)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("server not ready")
	}
	t.Cleanup(srv.Shutdown)
	return srv.ClientURL()
}

// connectSys dials the embedded server as the system account user.
func connectSys(t *testing.T, url string) *nats.Conn {
	t.Helper()
	nc, err := nats.Connect(url, nats.UserInfo("sys", "sys"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	return nc
}

// discoverRaw mirrors Cluster.discover against a bare connection: one
// publish, collect every reply until the window closes.
func discoverRaw(t *testing.T, nc *nats.Conn, subject string, payload []byte, window time.Duration) []json.RawMessage {
	t.Helper()
	inbox := nc.NewRespInbox()
	sub, err := nc.SubscribeSync(inbox)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := nc.PublishRequest(subject, inbox, payload); err != nil {
		t.Fatal(err)
	}
	_ = nc.Flush()
	deadline := time.Now().Add(window)
	var out []json.RawMessage
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		msg, err := sub.NextMsg(remaining)
		if err != nil {
			break
		}
		if !json.Valid(msg.Data) {
			continue
		}
		out = append(out, json.RawMessage(msg.Data))
	}
	return out
}

// TestJSMOverviewShape documents the exact reply shape of
// $SYS.REQ.SERVER.PING.JSZ from a real nats-server, so the history
// extractor knows which fields exist without extra NATS requests. In
// particular it settles whether server traffic counters (statsz) ride
// along with the JetStream data.
func TestJSMOverviewShape(t *testing.T) {
	url := runJSServer(t)
	nc := connectSys(t, url)

	payload, err := json.Marshal(map[string]bool{
		"accounts": true,
		"streams":  true,
		"consumer": true,
		"config":   true,
		"raft":     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	replies := discoverRaw(t, nc, "$SYS.REQ.SERVER.PING.JSZ", payload, 2*time.Second)
	if len(replies) != 1 {
		t.Fatalf("want 1 reply, got %d", len(replies))
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(replies[0], &top); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(top))
	for k := range top {
		keys = append(keys, k)
	}
	t.Logf("reply top-level keys: %v", keys)

	if raw, ok := top["statsz"]; ok {
		var st map[string]json.RawMessage
		_ = json.Unmarshal(raw, &st)
		sk := make([]string, 0, len(st))
		for k := range st {
			sk = append(sk, k)
		}
		t.Logf("statsz keys: %v", sk)
	} else {
		t.Log("statsz: NOT present")
	}

	var data map[string]json.RawMessage
	if err := json.Unmarshal(top["data"], &data); err != nil {
		t.Fatal(err)
	}
	dk := make([]string, 0, len(data))
	for k := range data {
		dk = append(dk, k)
	}
	t.Logf("data keys: %v", dk)
}
