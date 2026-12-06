package httpsrv

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"gopkg.in/yaml.v3"

	"github.com/1995parham/cheshmhayash/internal/ops/approval"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/metrics"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/store"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
)

func newTestServer(t *testing.T) (*Server, store.Store) {
	t.Helper()

	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	logger := log.New(io.Discard, "", 0)

	return New(":0", st, Options{SigningKey: approvalSigningKey}, logger), st
}

func doRequest(s *Server, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	s.e.ServeHTTP(rec, req)

	return rec
}

func TestHealth(t *testing.T) {
	s, _ := newTestServer(t)

	rec := doRequest(s, "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d want 200", rec.Code)
	}

	var body map[string]string

	_ = json.NewDecoder(rec.Body).Decode(&body)
	if body["status"] != "ok" {
		t.Errorf("status=%q want ok", body["status"])
	}
}

func TestGetManifestRoundTrip(t *testing.T) {
	s, st := newTestServer(t)

	m := &manifest.Manifest{
		Version:     manifest.Version,
		GeneratedAt: time.Date(2026, 5, 22, 10, 0, 0, 0, time.UTC),
		Scan:        manifest.ScanInfo{Context: "prod-js-a"},
		Entries: []manifest.Entry{{
			Cluster:    "prod-js-a",
			Stream:     "rides",
			Consumer:   "stale-one",
			Status:     "STALE",
			NumPending: 1000,
		}},
	}
	if err := st.Put(context.Background(), "m-1", m); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if rec := doRequest(s, "/manifest/m-1"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without token: status=%d want 401", rec.Code)
	}

	rec := doRequest(s, "/manifest/m-1?token="+signStored(t, s, st, approval.View))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}

	ct := rec.Header().Get(echo.HeaderContentType)
	if !strings.HasPrefix(ct, "application/yaml") {
		t.Errorf("content-type=%q want application/yaml", ct)
	}

	var got manifest.Manifest
	if err := yaml.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("yaml: %v", err)
	}

	if len(got.Entries) != 1 || got.Entries[0].Consumer != "stale-one" {
		t.Errorf("unexpected manifest: %+v", got)
	}
}

func TestGetManifestAcceptsApprovalTokenAfterApply(t *testing.T) {
	s, st := newTestServer(t)
	putManifest(t, st)

	tok := signStored(t, s, st, approval.Approve)
	if err := st.MarkApplied(context.Background(), "m-1"); err != nil {
		t.Fatalf("MarkApplied: %v", err)
	}

	if rec := doRequest(s, "/manifest/m-1?token="+tok); rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s; an applied manifest stays viewable with its approve token", rec.Code, rec.Body.String())
	}
}

func TestGetManifestDisabledWithoutKey(t *testing.T) {
	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	s := New(":0", st, Options{}, log.New(io.Discard, "", 0))
	putManifest(t, st)

	if rec := doRequest(s, "/manifest/m-1"); rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d want 404 (route absent without a signing key)", rec.Code)
	}
}

func TestGetManifestNotFound(t *testing.T) {
	s, _ := newTestServer(t)

	rec := doRequest(s, "/manifest/never-existed")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d want 404", rec.Code)
	}
}

func TestMetricsEndpointEnabled(t *testing.T) {
	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	logger := log.New(io.Discard, "", 0)
	s := New(":0", st, Options{Metrics: metrics.New("test")}, logger)

	rec := doRequest(s, "/metrics")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d want 200", rec.Code)
	}

	if !strings.Contains(rec.Body.String(), "cheshmhayash_ops_build_info") {
		t.Errorf("metrics output missing cheshmhayash_ops_build_info:\n%s", rec.Body.String())
	}
}

func TestMetricsEndpointDisabled(t *testing.T) {
	s, _ := newTestServer(t) // Options{} → no metrics registered

	rec := doRequest(s, "/metrics")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d want 404 (route absent without Metrics)", rec.Code)
	}
}

func TestGetManifestInvalidID(t *testing.T) {
	s, _ := newTestServer(t)
	// The router won't accept paths containing a slash, so we craft one
	// that's syntactically a single path segment but trips the store's
	// validator (leading dot).
	rec := doRequest(s, "/manifest/.hidden")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}
