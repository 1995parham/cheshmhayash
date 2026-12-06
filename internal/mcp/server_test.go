package mcp

import (
	"bufio"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/config"
	"github.com/1995parham/cheshmhayash/internal/natsx"
)

// emptyManager builds a Manager with no clusters. Enough to exercise
// protocol-level paths (initialize, tools/list, cluster_list, error
// formatting) without dialing NATS.
func emptyManager(t *testing.T) *natsx.Manager {
	t.Helper()
	mgr, err := natsx.NewManager(t.Context(), nil)
	if err != nil {
		t.Fatalf("empty manager: %v", err)
	}
	return mgr
}

func newTestServer(t *testing.T, mgr *natsx.Manager, write bool) *Server {
	t.Helper()
	return NewServer(mgr, slog.New(slog.DiscardHandler), write)
}

// connect runs srv on an in-memory transport and returns an initialized
// SDK client session to it.
func connect(t *testing.T, srv *Server) *sdk.ClientSession {
	t.Helper()
	st, ct := sdk.NewInMemoryTransports()
	ss, err := srv.sdk.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func callTool(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("call %s: want 1 content item, got %d", name, len(res.Content))
	}
	text, ok := res.Content[0].(*sdk.TextContent)
	if !ok {
		t.Fatalf("call %s: content is %T, want text", name, res.Content[0])
	}
	return text.Text, res.IsError
}

func listTools(t *testing.T, srv *Server) map[string]*sdk.Tool {
	t.Helper()
	res, err := connect(t, srv).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	out := map[string]*sdk.Tool{}
	for _, tl := range res.Tools {
		out[tl.Name] = tl
	}
	return out
}

// The stdio transport speaks newline-delimited JSON-RPC: negotiate the
// protocol version, answer a tool call, and end cleanly on EOF.
func TestStdioRoundTrip(t *testing.T) {
	srv := newTestServer(t, emptyManager(t), false)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(t.Context(), inR, outW) }()

	lines := bufio.NewScanner(outR)
	send := func(msg map[string]any) {
		t.Helper()
		msg["jsonrpc"] = "2.0"
		b, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	recv := func() map[string]any {
		t.Helper()
		if !lines.Scan() {
			t.Fatalf("no response: %v", lines.Err())
		}
		var m map[string]any
		if err := json.Unmarshal(lines.Bytes(), &m); err != nil {
			t.Fatalf("response not JSON %q: %v", lines.Text(), err)
		}
		return m
	}

	send(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "0"},
	}})
	init := recv()
	result, ok := init["result"].(map[string]any)
	if !ok {
		t.Fatalf("initialize: %+v", init)
	}
	if result["protocolVersion"] != "2025-06-18" {
		t.Errorf("protocolVersion = %v, want the client's 2025-06-18", result["protocolVersion"])
	}
	if _, ok := result["capabilities"].(map[string]any)["tools"]; !ok {
		t.Error("capabilities.tools missing")
	}
	if name := result["serverInfo"].(map[string]any)["name"]; name != "cheshmhayash" {
		t.Errorf("serverInfo.name = %v", name)
	}
	if !strings.Contains(result["instructions"].(string), "Read-only mode") {
		t.Errorf("instructions = %q", result["instructions"])
	}

	send(map[string]any{"method": "notifications/initialized"})
	send(map[string]any{"id": 2, "method": "tools/call", "params": map[string]any{"name": "cluster_list", "arguments": map[string]any{}}})
	call := recv()
	if call["id"].(float64) != 2 {
		t.Fatalf("tools/call answered %+v", call)
	}
	content := call["result"].(map[string]any)["content"].([]any)[0].(map[string]any)
	if content["type"] != "text" || content["text"] != "null" {
		t.Errorf("cluster_list content = %+v, want text null", content)
	}

	send(map[string]any{"id": 3, "method": "no/such/method"})
	if e, ok := recv()["error"].(map[string]any); !ok || int(e["code"].(float64)) != -32601 {
		t.Errorf("unknown method: error = %+v, want -32601", e)
	}

	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("Serve after EOF = %v, want nil", err)
	}
}

func TestToolsListReadOnly(t *testing.T) {
	tools := listTools(t, newTestServer(t, emptyManager(t), false))
	for _, n := range []string{"cluster_list", "server_ping", "stream_info", "jsm_overview", "jetstream_health"} {
		tl := tools[n]
		if tl == nil {
			t.Errorf("tools/list missing read tool %q", n)
			continue
		}
		if tl.Annotations == nil || !tl.Annotations.ReadOnlyHint {
			t.Errorf("%s: annotations = %+v, want readOnlyHint", n, tl.Annotations)
		}
	}
	for _, n := range []string{"stream_delete", "stream_purge", "server_kick", "stream_update", "consumer_delete", "server_reload", "meta_stepdown", "subject_sample"} {
		if tools[n] != nil {
			t.Errorf("tools/list exposes %q in read-only mode", n)
		}
	}
	// The hand-written schema reaches the client unchanged.
	schema, ok := tools["stream_info"].InputSchema.(map[string]any)
	if !ok || schema["additionalProperties"] != false {
		t.Errorf("stream_info inputSchema = %+v", tools["stream_info"].InputSchema)
	}
}

func TestToolsListWriteMode(t *testing.T) {
	tools := listTools(t, newTestServer(t, emptyManager(t), true))
	for _, n := range []string{
		"stream_delete", "stream_purge", "server_kick", "stream_update", "consumer_delete",
		"server_reload", "server_lame_duck", "meta_stepdown", "stream_stepdown", "consumer_stepdown",
	} {
		tl := tools[n]
		if tl == nil {
			t.Errorf("write mode missing tool %q", n)
			continue
		}
		a := tl.Annotations
		if a == nil || a.ReadOnlyHint || a.DestructiveHint == nil || !*a.DestructiveHint {
			t.Errorf("%s: annotations = %+v, want destructiveHint", n, a)
		}
	}
	if a := tools["stream_info"].Annotations; a == nil || !a.ReadOnlyHint {
		t.Errorf("stream_info in write mode: annotations = %+v, want readOnlyHint", a)
	}
}

func TestUnknownClusterReturnsToolError(t *testing.T) {
	cs := connect(t, newTestServer(t, emptyManager(t), false))
	text, isErr := callTool(t, cs, "server_ping", map[string]any{"cluster": "nope"})
	if !isErr || !strings.Contains(text, "not configured") {
		t.Errorf("server_ping on an unknown cluster = %q (isError %v)", text, isErr)
	}
}

func TestUnknownArgumentReturnsToolError(t *testing.T) {
	cs := connect(t, newTestServer(t, emptyManager(t), false))
	text, isErr := callTool(t, cs, "server_ping", map[string]any{"cluster": "x", "bogus": 1})
	if !isErr || !strings.Contains(text, "unknown field") {
		t.Errorf("server_ping with an unknown argument = %q (isError %v)", text, isErr)
	}
}

func TestUnknownToolReturnsProtocolError(t *testing.T) {
	cs := connect(t, newTestServer(t, emptyManager(t), false))
	if _, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: "stream_delete", Arguments: map[string]any{}}); err == nil {
		t.Fatal("stream_delete in read-only mode answered, want an error")
	}
}

func TestDestructiveToolRequiresConfirmInWriteMode(t *testing.T) {
	cs := connect(t, newTestServer(t, emptyManager(t), true))
	text, isErr := callTool(t, cs, "stream_delete", map[string]any{"cluster": "anything", "stream": "ORDERS", "confirm": false})
	if !isErr || !strings.Contains(text, "confirm") {
		t.Errorf("stream_delete with confirm=false = %q (isError %v)", text, isErr)
	}
}

// A read tool runs against a real NATS server and returns its raw reply.
func TestStreamInfoAgainstNATS(t *testing.T) {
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

	mgr, err := natsx.NewManager(t.Context(), []config.NATS{{Name: "local", URL: ns.ClientURL()}})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	cs := connect(t, newTestServer(t, mgr, false))

	text, isErr := callTool(t, cs, "stream_info", map[string]any{"cluster": "local", "stream": "rides"})
	if isErr {
		t.Fatalf("stream_info: %s", text)
	}
	var info struct {
		Config struct {
			Name string `json:"name"`
		} `json:"config"`
	}
	if err := json.Unmarshal([]byte(text), &info); err != nil || info.Config.Name != "rides" {
		t.Fatalf("stream_info = %s (%v)", text, err)
	}

	if text, _ := callTool(t, cs, "cluster_list", map[string]any{}); text != `["local"]` {
		t.Errorf("cluster_list = %s", text)
	}
}
