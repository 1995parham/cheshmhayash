package handler

import (
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	natstest "github.com/nats-io/nats-server/v2/test"

	"github.com/1995parham/cheshmhayash/internal/config"
	"github.com/1995parham/cheshmhayash/internal/metrics"
	"github.com/1995parham/cheshmhayash/internal/natsx"
)

// natsURLs returns the URL of a running server and of one that is gone.
func natsURLs(t *testing.T) (up, down string) {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	ns := natstest.RunServer(&opts)
	t.Cleanup(ns.Shutdown)

	// A port that was free a moment ago and has nothing listening now.
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	down = "nats://" + l.Addr().String()
	_ = l.Close()
	return ns.ClientURL(), down
}

func readyzOf(t *testing.T, mgr *natsx.Manager) (int, readyBody) {
	t.Helper()
	h := Mux(mgr, nil, Options{}, slog.New(slog.DiscardHandler), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
	var body readyBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /readyz: %v: %s", err, rec.Body.String())
	}
	return rec.Code, body
}

func TestReadyz(t *testing.T) {
	up, down := natsURLs(t)

	tests := []struct {
		name      string
		clusters  []config.NATS
		want      int
		connected map[string]bool
	}{
		{
			name:      "every cluster connected",
			clusters:  []config.NATS{{Name: "a", URL: up}},
			want:      http.StatusOK,
			connected: map[string]bool{"a": true},
		},
		{
			name:      "one cluster down still ready",
			clusters:  []config.NATS{{Name: "a", URL: up}, {Name: "b", URL: down}},
			want:      http.StatusOK,
			connected: map[string]bool{"a": true, "b": false},
		},
		{
			name:      "no cluster connected",
			clusters:  []config.NATS{{Name: "b", URL: down}},
			want:      http.StatusServiceUnavailable,
			connected: map[string]bool{"b": false},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr, err := natsx.NewManager(t.Context(), tt.clusters)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(mgr.Close)

			code, body := readyzOf(t, mgr)
			if code != tt.want {
				t.Fatalf("/readyz = %d, want %d: %+v", code, tt.want, body)
			}
			if body.Ready != (tt.want == http.StatusOK) {
				t.Fatalf("ready = %v with status %d", body.Ready, code)
			}
			if len(body.Clusters) != len(tt.connected) {
				t.Fatalf("got %d clusters, want %d", len(body.Clusters), len(tt.connected))
			}
			for _, c := range body.Clusters {
				if c.Connected != tt.connected[c.Name] {
					t.Errorf("cluster %s connected = %v (status %s), want %v", c.Name, c.Connected, c.Status, tt.connected[c.Name])
				}
				if c.OverviewAgeSeconds != nil {
					t.Errorf("cluster %s has an overview age without a cache", c.Name)
				}
			}
		})
	}
}

func TestReadyzWithoutClusters(t *testing.T) {
	code, body := readyzOf(t, nil)
	if code != http.StatusServiceUnavailable || body.Ready {
		t.Fatalf("/readyz without clusters = %d %+v, want 503", code, body)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	log := slog.New(slog.DiscardHandler)

	rec := httptest.NewRecorder()
	Mux(nil, nil, Options{}, log, nil).ServeHTTP(rec,
		httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/metrics without Metrics = %d, want 404", rec.Code)
	}

	// The SPA's fallback must not swallow /metrics.
	srv := httptest.NewServer(Mux(nil, nil, Options{StaticDir: t.TempDir(), Metrics: metrics.New("v-test")}, log, nil))
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), `cheshmhayash_build_info{version="v-test"} 1`) {
		t.Fatalf("/metrics = %d:\n%s", resp.StatusCode, b)
	}
}
