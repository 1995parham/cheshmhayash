package approval

import (
	"context"
	"errors"
	neturl "net/url"
	"strings"
	"testing"
	"time"

	"github.com/1995parham/cheshmhayash/internal/ops/infra/store"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
)

func sample() *manifest.Manifest {
	return &manifest.Manifest{
		Version:     manifest.Version,
		GeneratedAt: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC),
		Entries:     []manifest.Entry{{Cluster: "c", Stream: "s", Consumer: "x", NumPending: 10}},
	}
}

// fixedSigner returns a signer whose clock reads *now.
func fixedSigner(key string, ttl time.Duration, now *time.Time) *Signer {
	s := NewSigner(key, ttl)
	s.now = func() time.Time { return *now }

	return s
}

func TestNewSignerDisabledWithoutKey(t *testing.T) {
	if NewSigner("", time.Hour) != nil {
		t.Fatal("an empty key must disable signing")
	}

	if got := NewSigner("k", 0).TTL(); got != DefaultTTL {
		t.Fatalf("TTL=%s want %s", got, DefaultTTL)
	}
}

func TestSignVerify(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	s := fixedSigner("key", time.Hour, &now)
	m := sample()

	tok, err := s.Sign(Approve, "m-1", m)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	if err := s.Verify(Approve, "m-1", m, tok); err != nil {
		t.Fatalf("Verify: %v", err)
	}

	changed := sample()
	changed.Entries = append(changed.Entries, manifest.Entry{Cluster: "c", Stream: "s", Consumer: "y"})

	refusals := map[string]error{
		"other key":        fixedSigner("other", time.Hour, &now).Verify(Approve, "m-1", m, tok),
		"other id":         s.Verify(Approve, "m-2", m, tok),
		"other purpose":    s.Verify(View, "m-1", m, tok),
		"manifest changed": s.Verify(Approve, "m-1", changed, tok),
		"no separator":     s.Verify(Approve, "m-1", m, "garbage"),
		"bad expiry":       s.Verify(Approve, "m-1", m, "x."+strings.SplitN(tok, ".", 2)[1]),
		"extended expiry":  s.Verify(Approve, "m-1", m, "9999999999."+strings.SplitN(tok, ".", 2)[1]),
	}
	for name, err := range refusals {
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err=%v want ErrInvalid", name, err)
		}
	}
}

func TestVerifyExpired(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	s := fixedSigner("key", time.Hour, &now)
	m := sample()

	tok, err := s.Sign(Approve, "m-1", m)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	now = now.Add(59 * time.Minute)
	if err := s.Verify(Approve, "m-1", m, tok); err != nil {
		t.Fatalf("within TTL: %v", err)
	}

	now = now.Add(time.Minute)
	if err := s.Verify(Approve, "m-1", m, tok); !errors.Is(err, ErrExpired) {
		t.Fatalf("at expiry: err=%v want ErrExpired", err)
	}
}

func TestLinksSignTheStoredCopy(t *testing.T) {
	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	ctx := context.Background()

	// A monotonic, non-UTC time: what a caller holds in memory differs
	// from what the store reads back, so Links must sign the stored copy.
	m := sample()
	m.GeneratedAt = time.Now()

	if err := st.Put(ctx, "m-1", m); err != nil {
		t.Fatalf("Put: %v", err)
	}

	s := NewSigner("key", time.Hour)

	links, err := s.Links(ctx, st, "https://bot.example.com/", "m-1")
	if err != nil {
		t.Fatalf("Links: %v", err)
	}

	stored, err := st.Get(ctx, "m-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	for purpose, raw := range map[Purpose]string{Approve: links.Approve, View: links.View} {
		u, err := neturl.Parse(raw)
		if err != nil {
			t.Fatalf("parse %s: %v", raw, err)
		}

		wantPath := map[Purpose]string{Approve: "/approve/m-1", View: "/manifest/m-1"}[purpose]
		if u.Host != "bot.example.com" || u.Path != wantPath {
			t.Errorf("%s link=%s want host bot.example.com path %s", purpose, raw, wantPath)
		}

		if err := s.Verify(purpose, "m-1", stored, u.Query().Get("token")); err != nil {
			t.Errorf("%s token does not verify against the stored manifest: %v", purpose, err)
		}
	}

	if _, err := s.Links(ctx, st, "https://bot.example.com", "missing"); err == nil {
		t.Error("Links for a missing manifest must fail")
	}
}
