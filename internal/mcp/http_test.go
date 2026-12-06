package mcp

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/1995parham/cheshmhayash/internal/auth"
	"github.com/1995parham/cheshmhayash/internal/handler"
)

const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` +
	`{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`

// bearer adds an Authorization header to every request.
type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// newHTTPServer serves the MCP mux (`mcp --http`) with one static key.
func newHTTPServer(t *testing.T, opts HTTPOptions) *httptest.Server {
	t.Helper()
	srv := newTestServer(t, emptyManager(t), false)
	keys := []auth.KeyMatcher{{Name: "ci", Value: "s3cret"}}
	ts := httptest.NewServer(handler.MCPMux(srv.HTTPHandler(opts), nil, keys, slog.New(slog.DiscardHandler)))
	t.Cleanup(ts.Close)
	return ts
}

// reply is what a test reads from one HTTP answer.
type reply struct {
	status int
	header http.Header
	body   string
}

func post(t *testing.T, url, token, origin string) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(initializeBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return reply{status: resp.StatusCode, header: resp.Header, body: string(body)}
}

// The SDK client talks to /mcp through the bearer-key middleware.
func TestHTTPClientWithBearerKey(t *testing.T) {
	ts := newHTTPServer(t, HTTPOptions{})
	transport := &sdk.StreamableClientTransport{
		Endpoint:   ts.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{token: "s3cret", next: http.DefaultTransport}},
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = cs.Close() }()
	if text, isErr := callTool(t, cs, "cluster_list", map[string]any{}); isErr || text != "null" {
		t.Fatalf("cluster_list = %q (isError %v)", text, isErr)
	}
}

func TestHTTPAuth(t *testing.T) {
	ts := newHTTPServer(t, HTTPOptions{})
	for _, tt := range []struct {
		name, token string
		want        int
	}{
		{"no token", "", http.StatusUnauthorized},
		{"wrong token", "nope", http.StatusUnauthorized},
		{"static key", "s3cret", http.StatusOK},
	} {
		r := post(t, ts.URL+"/mcp", tt.token, "")
		if r.status != tt.want {
			t.Errorf("%s: status %d, want %d", tt.name, r.status, tt.want)
		}
		if tt.want == http.StatusUnauthorized && !strings.HasPrefix(r.header.Get("WWW-Authenticate"), "Bearer ") {
			t.Errorf("%s: WWW-Authenticate = %q", tt.name, r.header.Get("WWW-Authenticate"))
		}
	}

	resp, err := http.Get(ts.URL + "/healthz") //nolint:noctx // a test probe
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("/healthz = %d, want 204", resp.StatusCode)
	}
}

func TestHTTPOriginCheck(t *testing.T) {
	ts := newHTTPServer(t, HTTPOptions{AllowedOrigins: []string{"http://localhost:6274", "https://Panel.Example.com/"}})
	for _, tt := range []struct {
		origin string
		want   int
	}{
		{"", http.StatusOK},
		{"http://localhost:6274", http.StatusOK},
		{"https://panel.example.com", http.StatusOK},
		{"http://evil.example", http.StatusForbidden},
		{"http://localhost:6275", http.StatusForbidden},
		{"null", http.StatusForbidden},
	} {
		r := post(t, ts.URL+"/mcp", "s3cret", tt.origin)
		if r.status != tt.want {
			t.Errorf("Origin %q: status %d, want %d (%s)", tt.origin, r.status, tt.want, r.body)
		}
	}
}

func TestHTTPSessions(t *testing.T) {
	stateful := post(t, newHTTPServer(t, HTTPOptions{}).URL+"/mcp", "s3cret", "")
	if stateful.header.Get("Mcp-Session-Id") == "" {
		t.Error("stateful initialize set no Mcp-Session-Id")
	}
	stateless := post(t, newHTTPServer(t, HTTPOptions{Stateless: true}).URL+"/mcp", "s3cret", "")
	if stateless.status != http.StatusOK {
		t.Fatalf("stateless initialize = %d", stateless.status)
	}
	if id := stateless.header.Get("Mcp-Session-Id"); id != "" {
		t.Errorf("stateless initialize set Mcp-Session-Id %q", id)
	}
}
