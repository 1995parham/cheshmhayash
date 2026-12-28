package httpsrv

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/ops/approval"
	"github.com/1995parham/cheshmhayash/internal/ops/audit"
	"github.com/1995parham/cheshmhayash/internal/ops/cleanup"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/store"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
	"github.com/1995parham/cheshmhayash/internal/ops/protect"
)

// approvalSigningKey is the shared signing key used by every approval-test
// server. Kept as a package constant rather than a parameter so unparam
// does not flag it on newApprovalServer.
const approvalSigningKey = "key"

func newApprovalServer(t *testing.T) (*Server, store.Store) {
	t.Helper()

	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	connector := func(string) (*nats.Conn, func(), error) {
		// Tests don't reach this — applyManifest is stubbed.
		return nil, func() {}, nil
	}

	return New(":0", st, Options{SigningKey: approvalSigningKey, Connector: connector}, log.New(io.Discard, "", 0)), st
}

// testID is the manifest ID the approval tests store and sign.
const testID = "m-1"

// putManifest stores a one-entry manifest under testID.
func putManifest(t *testing.T, st store.Store) {
	t.Helper()

	id := testID

	m := &manifest.Manifest{
		Version:     manifest.Version,
		GeneratedAt: time.Now(),
		Entries: []manifest.Entry{{
			Cluster:    "c",
			Stream:     "s",
			Consumer:   "stale-one",
			NumPending: 10,
		}},
	}
	if err := st.Put(context.Background(), id, m); err != nil {
		t.Fatalf("Put: %v", err)
	}
}

// signStored signs a token for purpose on the stored copy of testID, as
// the bot does when it builds a link.
func signStored(t *testing.T, s *Server, st store.Store, p approval.Purpose) string {
	t.Helper()

	id := testID

	m, err := st.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	tok, err := s.signer.Sign(p, id, m)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	return tok
}

func doMethod(s *Server, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), method, path, nil)
	s.e.ServeHTTP(rec, req)

	return rec
}

// stubApply replaces the apply bridge for the test and counts its calls.
func stubApply(t *testing.T, result *cleanup.Result, err error) *int {
	t.Helper()

	orig := applyManifest

	t.Cleanup(func() { applyManifest = orig })

	calls := 0
	applyManifest = func(_ context.Context, _ *manifest.Manifest, _ cleanup.Connector, _ *protect.Protector) (*cleanup.Result, error) {
		calls++

		return result, err
	}

	return &calls
}

func TestApprovalPreviewRequiresToken(t *testing.T) {
	s, st := newApprovalServer(t)
	putManifest(t, st)

	if rec := doMethod(s, http.MethodGet, "/approve/m-1?token=wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d want 401", rec.Code)
	}
}

// TestApprovalPreviewRejectsMalformedID guards against reflecting an
// unvalidated id into the response (reflected XSS): a malformed id is
// rejected with 400 before the token check or any echo of the value.
func TestApprovalPreviewRejectsMalformedID(t *testing.T) {
	s, _ := newApprovalServer(t)

	// "<script>" url-encoded; the would-be XSS payload must never reach the body.
	rec := doMethod(s, http.MethodGet, "/approve/%3Cscript%3E?token=wrong")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d want 400", rec.Code)
	}

	if contains(rec.Body.String(), "<script>") {
		t.Errorf("malformed id reflected into body: %s", rec.Body.String())
	}
}

func TestApprovalPreviewHappyPath(t *testing.T) {
	s, st := newApprovalServer(t)
	putManifest(t, st)

	rec := doMethod(s, http.MethodGet, "/approve/m-1?token="+signStored(t, s, st, approval.Approve))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}

	if !contains(rec.Body.String(), "stale-one") {
		t.Errorf("preview missing entry: %s", rec.Body.String())
	}
}

func TestApprovalRefusesViewToken(t *testing.T) {
	s, st := newApprovalServer(t)
	putManifest(t, st)
	calls := stubApply(t, &cleanup.Result{}, nil)

	rec := doMethod(s, http.MethodPost, "/approve/m-1?token="+signStored(t, s, st, approval.View))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d want 401: a viewer token must not approve", rec.Code)
	}

	if *calls != 0 {
		t.Fatalf("apply ran %d times", *calls)
	}
}

func TestApprovalDoBadToken(t *testing.T) {
	s, st := newApprovalServer(t)
	putManifest(t, st)

	if rec := doMethod(s, http.MethodPost, "/approve/m-1?token=wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d want 401", rec.Code)
	}
}

func TestApprovalDoHappyPathIsSingleUse(t *testing.T) {
	s, st := newApprovalServer(t)
	putManifest(t, st)

	calls := stubApply(t, &cleanup.Result{Deleted: 1, Events: []cleanup.Event{{
		Cluster: "c", Stream: "s", Consumer: "x", Action: cleanup.ActionDeleted,
	}}}, nil)

	path := "/approve/m-1?token=" + signStored(t, s, st, approval.Approve)

	rec := doMethod(s, http.MethodPost, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}

	var body struct {
		Summary string          `json:"summary"`
		Events  []cleanup.Event `json:"events"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil { //nolint:musttag // anonymous struct has explicit json tags above
		t.Fatalf("decode: %v", err)
	}

	if !contains(body.Summary, "1 deleted") {
		t.Errorf("summary=%q", body.Summary)
	}

	if len(body.Events) != 1 || body.Events[0].Action != cleanup.ActionDeleted {
		t.Errorf("events=%+v", body.Events)
	}

	// The same URL again: 410 Gone for both the preview and the apply,
	// and apply does not run a second time.
	if rec := doMethod(s, http.MethodPost, path); rec.Code != http.StatusGone {
		t.Fatalf("second POST status=%d want 410", rec.Code)
	}

	if rec := doMethod(s, http.MethodGet, path); rec.Code != http.StatusGone {
		t.Fatalf("GET after apply status=%d want 410", rec.Code)
	}

	if *calls != 1 {
		t.Fatalf("apply ran %d times, want 1", *calls)
	}
}

// TestApprovalAuditsStartBeforeApply checks that the audit log holds the
// start of an approved apply before any delete runs, so a crash mid-apply
// still leaves a record.
func TestApprovalAuditsStartBeforeApply(t *testing.T) {
	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	logPath := filepath.Join(t.TempDir(), "audit.log")

	al, err := audit.NewLogger(logPath)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}

	t.Cleanup(func() { _ = al.Close() })

	connector := func(string) (*nats.Conn, func(), error) { return nil, func() {}, nil }
	s := New(":0", st, Options{SigningKey: approvalSigningKey, Connector: connector, Audit: al}, log.New(io.Discard, "", 0))
	putManifest(t, st)

	orig := applyManifest

	t.Cleanup(func() { applyManifest = orig })

	var atApply string

	applyManifest = func(_ context.Context, _ *manifest.Manifest, _ cleanup.Connector, _ *protect.Protector) (*cleanup.Result, error) {
		b, _ := os.ReadFile(logPath) //nolint:gosec // test-owned temp file
		atApply = string(b)

		return &cleanup.Result{Deleted: 1}, nil
	}

	if rec := doMethod(s, http.MethodPost, "/approve/m-1?token="+signStored(t, s, st, approval.Approve)); rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}

	if !strings.Contains(atApply, `"approve.apply.start"`) {
		t.Errorf("audit log when apply started = %q, want an approve.apply.start event", atApply)
	}

	if b, _ := os.ReadFile(logPath); !strings.Contains(string(b), `"approve.apply"`) { //nolint:gosec // test-owned temp file
		t.Errorf("audit log after apply = %q, want the approve.apply result event", b)
	}
}

func TestApprovalFailedApplyWithNoDeletionCanRetry(t *testing.T) {
	s, st := newApprovalServer(t)
	putManifest(t, st)
	stubApply(t, &cleanup.Result{}, errors.New("nats unreachable"))

	path := "/approve/m-1?token=" + signStored(t, s, st, approval.Approve)

	if rec := doMethod(s, http.MethodPost, path); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d want 500", rec.Code)
	}

	if applied, _ := st.Applied(context.Background(), "m-1"); applied {
		t.Fatal("an apply that deleted nothing must give the URL back")
	}
}

func TestApprovalPartialApplyStaysUsed(t *testing.T) {
	s, st := newApprovalServer(t)
	putManifest(t, st)
	stubApply(t, &cleanup.Result{Deleted: 1, Failed: 1}, errors.New("one delete failed"))

	path := "/approve/m-1?token=" + signStored(t, s, st, approval.Approve)

	if rec := doMethod(s, http.MethodPost, path); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d want 500", rec.Code)
	}

	if rec := doMethod(s, http.MethodPost, path); rec.Code != http.StatusGone {
		t.Fatalf("status=%d want 410 after a partial apply", rec.Code)
	}
}

func TestApprovalRefusesChangedManifest(t *testing.T) {
	s, st := newApprovalServer(t)
	putManifest(t, st)
	calls := stubApply(t, &cleanup.Result{}, nil)

	tok := signStored(t, s, st, approval.Approve)

	// Someone rewrites the manifest after the link went out.
	m, _ := st.Get(context.Background(), "m-1")
	m.Entries = append(m.Entries, manifest.Entry{Cluster: "c", Stream: "s", Consumer: "added-later"})

	if err := st.Put(context.Background(), "m-1", m); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if rec := doMethod(s, http.MethodPost, "/approve/m-1?token="+tok); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d want 401 for a changed manifest", rec.Code)
	}

	if *calls != 0 {
		t.Fatalf("apply ran %d times", *calls)
	}
}

func TestApprovalRefusesExpiredToken(t *testing.T) {
	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	connector := func(string) (*nats.Conn, func(), error) { return nil, func() {}, nil }
	s := New(":0", st, Options{SigningKey: approvalSigningKey, ApprovalTTL: time.Nanosecond, Connector: connector}, log.New(io.Discard, "", 0))
	putManifest(t, st)

	// A one-nanosecond TTL rounds the expiry down to the current second,
	// so the token is already expired when it is checked.
	rec := doMethod(s, http.MethodGet, "/approve/m-1?token="+signStored(t, s, st, approval.Approve))
	if rec.Code != http.StatusUnauthorized || !contains(rec.Body.String(), "expired") {
		t.Fatalf("status=%d body=%s want 401 token expired", rec.Code, rec.Body.String())
	}
}

func TestApprovalDisabledWithoutKey(t *testing.T) {
	st, _ := store.NewFile(t.TempDir())
	connector := func(string) (*nats.Conn, func(), error) { return nil, func() {}, nil }
	s := New(":0", st, Options{Connector: connector}, log.New(io.Discard, "", 0))

	if rec := doMethod(s, http.MethodGet, "/approve/m-1?token=anything"); rec.Code == http.StatusOK {
		t.Fatalf("expected non-200 when approval disabled; got %d", rec.Code)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}

	return false
}

// cleanup.Apply reports an unreachable cluster as failed entries with a nil
// error, so this test runs the real apply with a connector that fails.
func TestApprovalUnreachableClusterCanRetry(t *testing.T) {
	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	connector := func(string) (*nats.Conn, func(), error) { return nil, nil, errors.New("nats unreachable") }
	s := New(":0", st, Options{SigningKey: approvalSigningKey, Connector: connector}, log.New(io.Discard, "", 0))
	putManifest(t, st)

	rec := doMethod(s, http.MethodPost, "/approve/m-1?token="+signStored(t, s, st, approval.Approve))
	if !contains(rec.Body.String(), "1 failed") {
		t.Fatalf("body=%s want the failed entry in the summary", rec.Body.String())
	}

	if applied, _ := st.Applied(context.Background(), testID); applied {
		t.Fatal("an apply that deleted nothing must give the URL back")
	}
}

// A person who closes the page must not stop an approved apply half-way.
func TestApprovalOutlivesTheClient(t *testing.T) {
	s, st := newApprovalServer(t)
	putManifest(t, st)

	orig := applyManifest

	t.Cleanup(func() { applyManifest = orig })

	ctx, cancel := context.WithCancel(context.Background())

	var applyErr error

	applyManifest = func(ctx context.Context, _ *manifest.Manifest, _ cleanup.Connector, _ *protect.Protector) (*cleanup.Result, error) {
		cancel()

		applyErr = ctx.Err()

		return &cleanup.Result{Deleted: 1}, nil
	}

	path := "/approve/m-1?token=" + signStored(t, s, st, approval.Approve)
	s.e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil))

	if applyErr != nil {
		t.Fatalf("apply context ended with the request: %v", applyErr)
	}
}
