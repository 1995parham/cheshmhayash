package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/config"
	"github.com/1995parham/cheshmhayash/internal/natsx"
)

// newAPIServer serves the API for one cluster, "local", on a NATS server
// without JetStream, so every $JS.API request has no responders.
func newAPIServer(t *testing.T) *httptest.Server {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	ns := natstest.RunServer(&opts)
	t.Cleanup(ns.Shutdown)

	mgr, err := natsx.NewManager(t.Context(), []config.NATS{{Name: "local", URL: ns.ClientURL()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)

	srv := httptest.NewServer(Mux(mgr, nil, Options{API: true}, slog.New(slog.DiscardHandler), nil))
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, method, url string, body []byte) (int, apiError) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var e apiError
	_ = json.NewDecoder(resp.Body).Decode(&e)
	return resp.StatusCode, e
}

// The dashboard answers no CORS and refuses cross-origin unsafe requests,
// so a session cookie cannot be used by another site's page.
func TestMuxRefusesCrossOrigin(t *testing.T) {
	h := Mux(nil, nil, Options{API: true}, slog.New(slog.DiscardHandler), nil)
	// meta-stepdown without ?confirm=true answers 428 before it needs a
	// cluster, so a request that gets through shows as 428.
	const path = "/api/jsm/clusters/local/actions/meta-stepdown"

	tests := []struct {
		name   string
		header map[string]string
		want   int
	}{
		{name: "no browser headers", want: http.StatusPreconditionRequired},
		{name: "same origin", header: map[string]string{"Sec-Fetch-Site": "same-origin"}, want: http.StatusPreconditionRequired},
		{name: "cross site", header: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: http.StatusForbidden},
		{name: "foreign origin", header: map[string]string{"Origin": "https://evil.example"}, want: http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://panel.example"+path, nil)
			for k, v := range tt.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("POST = %d, want %d", rec.Code, tt.want)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
				t.Fatalf("Access-Control-Allow-Origin = %q, want none", got)
			}
		})
	}
}

func TestMuxSecurityHeaders(t *testing.T) {
	h := Mux(nil, nil, Options{API: true}, slog.New(slog.DiscardHandler), nil)
	for _, path := range []string{"/api/version", "/healthz", "/api/nope"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		for k, want := range map[string]string{
			"Content-Security-Policy": contentSecurityPolicy,
			"X-Content-Type-Options":  "nosniff",
			"Referrer-Policy":         "strict-origin-when-cross-origin",
			"X-Frame-Options":         "DENY",
		} {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("GET %s: %s = %q, want %q", path, k, got, want)
			}
		}
	}
}

// `mcp --http` serves non-browser clients with bearer tokens: it keeps
// open CORS and does not refuse requests that carry an Origin.
func TestMCPMuxAllowsCrossOrigin(t *testing.T) {
	mcp := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) })
	h := MCPMux(mcp, nil, nil, slog.New(slog.DiscardHandler))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://mcp.example/mcp", strings.NewReader("{}"))
	req.Header.Set("Origin", "http://localhost:6274")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /mcp = %d, want 202", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
	}
}

// Path values become subject tokens; one that would change the subject is
// a 400 and never reaches NATS.
func TestInvalidSubjectTokens(t *testing.T) {
	srv := newAPIServer(t)
	for _, tt := range []struct{ method, path string }{
		{http.MethodGet, "/api/jsm/clusters/local/streams/a.b"},
		{http.MethodGet, "/api/jsm/clusters/local/streams/%3E"},
		{http.MethodGet, "/api/jsm/clusters/local/streams/a%20b/consumers"},
		{http.MethodGet, "/api/jsm/clusters/local/streams/s/consumers/*"},
		{http.MethodDelete, "/api/jsm/clusters/local/streams/s/consumers/c.%3E?confirm=true"},
		{http.MethodPost, "/api/jsm/clusters/local/streams/a.*/purge?confirm=true"},
		{http.MethodGet, "/api/admin/clusters/local/servers/X.Y/varz"},
		{http.MethodGet, "/api/admin/clusters/local/accounts/A.%3E/info"},
		{http.MethodPost, "/api/admin/clusters/local/servers/*/actions/reload"},
	} {
		code, e := do(t, tt.method, srv.URL+tt.path, nil)
		if code != http.StatusBadRequest {
			t.Errorf("%s %s = %d, want 400", tt.method, tt.path, code)
			continue
		}
		if !strings.Contains(e.Message, natsx.ErrInvalidToken.Error()) {
			t.Errorf("%s %s: message %q", tt.method, tt.path, e.Message)
		}
	}
}

// A consumer name with a leading dash is valid; it reaches NATS, which
// here has no JetStream and so no responders.
func TestLeadingDashReachesNATS(t *testing.T) {
	srv := newAPIServer(t)
	code, e := do(t, http.MethodGet, srv.URL+"/api/jsm/clusters/local/streams/s/consumers/-abc", nil)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("GET = %d (%s), want 503", code, e.Message)
	}
	if !strings.Contains(e.Message, "no NATS server answered") {
		t.Fatalf("message = %q", e.Message)
	}
}

func TestUpdateStreamBodyLimit(t *testing.T) {
	srv := newAPIServer(t)
	big := fmt.Appendf(nil, `{"description":%q}`, strings.Repeat("x", maxStreamConfigBytes))
	code, e := do(t, http.MethodPut, srv.URL+"/api/jsm/clusters/local/streams/s", big)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("PUT = %d (%s), want 413", code, e.Message)
	}
}

func TestUpstreamErrorStatus(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	for _, tt := range []struct {
		err  error
		want int
	}{
		{natsx.ValidToken("stream", "a.b"), http.StatusBadRequest},
		{fmt.Errorf("request x: %w", nats.ErrNoResponders), http.StatusServiceUnavailable},
		{fmt.Errorf("request x: %w", nats.ErrTimeout), http.StatusGatewayTimeout},
		{errors.New("boom"), http.StatusBadGateway},
	} {
		rec := httptest.NewRecorder()
		upstreamError(rec, log, tt.err)
		if rec.Code != tt.want {
			t.Errorf("upstreamError(%v) = %d, want %d", tt.err, rec.Code, tt.want)
		}
	}
}

func TestStatusRecorderUnwrap(t *testing.T) {
	inner := httptest.NewRecorder()
	rw := &statusRecorder{ResponseWriter: inner, status: http.StatusOK}
	if rw.Unwrap() != inner {
		t.Fatal("Unwrap does not return the wrapped writer")
	}
	if err := http.NewResponseController(rw).Flush(); err != nil {
		t.Fatalf("Flush through ResponseController: %v", err)
	}
	if !inner.Flushed {
		t.Fatal("inner writer was not flushed")
	}
}

// "null" is valid JSON that decodes to a nil map.
func TestUpdateStreamNullBody(t *testing.T) {
	srv := newAPIServer(t)
	code, e := do(t, http.MethodPut, srv.URL+"/api/jsm/clusters/local/streams/s", []byte("null"))
	if code != http.StatusBadRequest {
		t.Fatalf("PUT = %d (%s), want 400", code, e.Message)
	}
}

// The "*" wildcard of Access-Control-Allow-Headers does not cover
// Authorization, and a page reads Mcp-Session-Id only when it is exposed.
func TestMCPMuxPreflightAllowsBearer(t *testing.T) {
	h := MCPMux(http.NotFoundHandler(), nil, nil, slog.New(slog.DiscardHandler))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "/mcp", nil))
	if got := rec.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(got, "Authorization") {
		t.Errorf("Access-Control-Allow-Headers = %q, want Authorization in it", got)
	}
	if got := rec.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(got, "Mcp-Session-Id") {
		t.Errorf("Access-Control-Expose-Headers = %q, want Mcp-Session-Id in it", got)
	}
}
