package bot

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/1995parham/cheshmhayash/internal/ops/audit"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/config"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
)

func TestScheduleLocation(t *testing.T) {
	loc, err := scheduleLocation("")
	if err != nil || loc != time.UTC {
		t.Errorf("empty timezone = %v, %v; want UTC", loc, err)
	}

	loc, err = scheduleLocation("Asia/Tehran")
	if err != nil || loc.String() != "Asia/Tehran" {
		t.Errorf("Asia/Tehran = %v, %v", loc, err)
	}

	b := validBot("")
	b.Timezone = "Mars/Olympus_Mons"

	if err := validateBotConfig(&b); err == nil {
		t.Error("unknown timezone accepted")
	}
}

// The auto-delete path writes an audit event before it applies anything, so
// a run that dies half-way still leaves a trace of having started.
func TestAutoDeleteAuditsBeforeApply(t *testing.T) {
	// No natscli contexts: every cluster fails to connect, nothing is deleted.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	path := filepath.Join(t.TempDir(), "audit.jsonl")

	auditLog, err := audit.NewLogger(path)
	if err != nil {
		t.Fatalf("audit: %v", err)
	}

	t.Cleanup(func() { _ = auditLog.Close() })

	m := &manifest.Manifest{
		Version:     manifest.Version,
		GeneratedAt: time.Now().UTC(),
		Entries:     []manifest.Entry{{Cluster: "absent", Stream: "rides", Consumer: "orphan"}},
	}

	logger := slog.New(slog.DiscardHandler)

	if _, err := autoDelete(t.Context(), config.Schedule{Name: "nightly"}, m, &dispatcher{}, auditLog, nil, logger); err != nil {
		t.Fatalf("autoDelete: %v", err)
	}

	b, err := os.ReadFile(path) //nolint:gosec // path is test-controlled
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}

	var kinds []string

	for line := range strings.Lines(string(b)) {
		var ev audit.Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}

		kinds = append(kinds, ev.Kind)
	}

	if want := []string{"auto-delete.start", "auto-delete"}; !slices.Equal(kinds, want) {
		t.Errorf("audit kinds = %v, want %v", kinds, want)
	}
}

// lifecycleConfig is a bot config that starts quickly and fires no schedule
// during a test.
func lifecycleConfig(t *testing.T, listen string) *config.Config {
	t.Helper()

	cfg := &config.Config{Bot: validBot("")}
	cfg.Bot.Store = "file://" + t.TempDir()
	cfg.Bot.Schedules[0].Cron = "@yearly"
	cfg.Bot.HTTP.Listen = listen

	return cfg
}

// serve returns once its context is cancelled, after the HTTP listener has
// stopped, and well inside the shutdown deadline.
func TestServeStopsOnCancel(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cfg := lifecycleConfig(t, "127.0.0.1:0")
	cfg.Bot.SigningKey = "0123456789abcdef"

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- serve(ctx, cfg, slog.New(slog.DiscardHandler)) }()

	// Let the listeners start before asking them to stop.
	time.Sleep(200 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve = %v, want nil on cancel", err)
		}
	case <-time.After(shutdownTimeout / 2):
		t.Fatal("serve did not return after cancel")
	}
}

// A listener that cannot start stops the bot with an error instead of
// leaving it running without its approval endpoint.
func TestServeFailsWhenHTTPListenerFails(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	busy, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	t.Cleanup(func() { _ = busy.Close() })

	cfg := lifecycleConfig(t, busy.Addr().String())
	done := make(chan error, 1)

	go func() { done <- serve(t.Context(), cfg, slog.New(slog.DiscardHandler)) }()

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "http listener") {
			t.Errorf("serve = %v, want an http listener error", err)
		}
	case <-time.After(shutdownTimeout / 2):
		t.Fatal("serve did not return after the listener failed")
	}
}
