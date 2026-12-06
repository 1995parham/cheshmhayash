package httpsrv

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"strings"
	"testing"
	"time"

	"github.com/1995parham/cheshmhayash/internal/ops/infra/store"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
)

func newSlashServer(t *testing.T, token string) (*Server, store.Store) {
	t.Helper()

	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	return New(":0", st, Options{SigningKey: token}, log.New(io.Discard, "", 0)), st
}

func doSlash(s *Server, form neturl.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/slash", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	rec := httptest.NewRecorder()
	s.e.ServeHTTP(rec, req)

	return rec
}

func decodeSlash(t *testing.T, rec *httptest.ResponseRecorder) slashResponse {
	t.Helper()

	var got slashResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}

	return got
}

func TestSlashRequiresToken(t *testing.T) {
	s, _ := newSlashServer(t, "secret-token")

	rec := doSlash(s, neturl.Values{"token": {"wrong"}, "text": {"list"}})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d want 401", rec.Code)
	}
}

func TestSlashHelpOnEmptyText(t *testing.T) {
	s, _ := newSlashServer(t, "secret-token")

	rec := doSlash(s, neturl.Values{"token": {"secret-token"}, "text": {""}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}

	got := decodeSlash(t, rec)
	if !strings.Contains(got.Text, "/cheshmhayash list") {
		t.Errorf("help missing: %q", got.Text)
	}
}

func TestSlashListEmpty(t *testing.T) {
	s, _ := newSlashServer(t, "tok")
	rec := doSlash(s, neturl.Values{"token": {"tok"}, "text": {"list"}})

	got := decodeSlash(t, rec)
	if !strings.Contains(got.Text, "no manifests") {
		t.Errorf("text=%q", got.Text)
	}
}

func TestSlashListAndShow(t *testing.T) {
	s, st := newSlashServer(t, "tok")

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

	list := decodeSlash(t, doSlash(s, neturl.Values{"token": {"tok"}, "text": {"list"}}))
	if !strings.Contains(list.Text, "m-1") {
		t.Errorf("list missing id: %q", list.Text)
	}

	show := decodeSlash(t, doSlash(s, neturl.Values{"token": {"tok"}, "text": {"show m-1"}}))
	if !strings.Contains(show.Text, "stale-one") {
		t.Errorf("show missing entry: %q", show.Text)
	}
}

func TestSlashShowMissing(t *testing.T) {
	s, _ := newSlashServer(t, "tok")
	rec := doSlash(s, neturl.Values{"token": {"tok"}, "text": {"show absent-id"}})

	got := decodeSlash(t, rec)
	if !strings.Contains(got.Text, "not found") {
		t.Errorf("show missing should say not-found: %q", got.Text)
	}
}

func TestSlashUnknownSubcommand(t *testing.T) {
	s, _ := newSlashServer(t, "tok")

	got := decodeSlash(t, doSlash(s, neturl.Values{"token": {"tok"}, "text": {"frobnicate"}}))
	if !strings.Contains(got.Text, "unknown subcommand") {
		t.Errorf("text=%q", got.Text)
	}
}

func TestSlashTokenSeparateFromSigningKey(t *testing.T) {
	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	var logs bytes.Buffer

	s := New(":0", st, Options{SigningKey: "hmac-key", SlashToken: "slash-tok"}, log.New(&logs, "", 0))

	if rec := doSlash(s, neturl.Values{"token": {"hmac-key"}, "text": {"list"}}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signing_key as slash token: status=%d want 401", rec.Code)
	}

	if rec := doSlash(s, neturl.Values{"token": {"slash-tok"}, "text": {"list"}}); rec.Code != http.StatusOK {
		t.Fatalf("slash_token: status=%d want 200", rec.Code)
	}

	if strings.Contains(logs.String(), "WARN") {
		t.Errorf("no warning expected when slash_token is set: %q", logs.String())
	}
}

// TestSlashTokenFallsBackToSigningKey keeps deployments that only have
// signing_key working, and warns about it at start.
func TestSlashTokenFallsBackToSigningKey(t *testing.T) {
	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	var logs bytes.Buffer

	s := New(":0", st, Options{SigningKey: "hmac-key"}, log.New(&logs, "", 0))

	if rec := doSlash(s, neturl.Values{"token": {"hmac-key"}, "text": {"list"}}); rec.Code != http.StatusOK {
		t.Fatalf("fallback: status=%d want 200", rec.Code)
	}

	if !strings.Contains(logs.String(), "WARN: bot.slash_token is not set") {
		t.Errorf("missing fallback warning: %q", logs.String())
	}
}

func TestSlashTokenWithoutSigningKey(t *testing.T) {
	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	s := New(":0", st, Options{SlashToken: "slash-tok"}, log.New(io.Discard, "", 0))

	if rec := doSlash(s, neturl.Values{"token": {"slash-tok"}, "text": {"list"}}); rec.Code != http.StatusOK {
		t.Fatalf("status=%d want 200", rec.Code)
	}

	if rec := doRequest(s, "/manifest/m-1?token=x"); rec.Code != http.StatusNotFound {
		t.Fatalf("/manifest without signing_key: status=%d want 404", rec.Code)
	}
}

func TestSlashDisabledWithoutToken(t *testing.T) {
	// New(..., "", ...) must not register /slash.
	s, _ := newSlashServer(t, "")

	rec := doSlash(s, neturl.Values{"token": {""}, "text": {"list"}})
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 404/405 when slash disabled, got %d", rec.Code)
	}
}
