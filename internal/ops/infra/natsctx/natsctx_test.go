package natsctx

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// writeContext writes a natscli context file under $XDG_CONFIG_HOME, which
// the test points at a temporary directory.
func writeContext(t *testing.T, xdg, name string, body map[string]any) {
	t.Helper()

	dir := filepath.Join(xdg, "nats", "context")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, name+".json"), b, 0o600); err != nil {
		t.Fatalf("write context: %v", err)
	}
}

// startServer boots an in-process server that requires a user and password,
// with JetStream on.
func startServer(t *testing.T) *natsserver.Server {
	t.Helper()

	srv, err := natsserver.NewServer(&natsserver.Options{
		Port:      -1,
		Username:  "ops",
		Password:  "s3cret",
		JetStream: true,
		StoreDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	go srv.Start()

	t.Cleanup(srv.Shutdown)

	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("server not ready")
	}

	return srv
}

// TestConnectRejectsPathTraversal guards against a chat-supplied context
// name escaping the context directory via separators or "..". Connect,
// Probe and APIPrefix must fail before touching the filesystem.
func TestConnectRejectsPathTraversal(t *testing.T) {
	bad := []string{
		"",
		"..",
		"../../etc/passwd",
		"../secret",
		"sub/dir",
		`back\slash`,
		"/etc/passwd",
	}

	for _, name := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := Connect(t.Context(), name); err == nil {
				t.Errorf("Connect(%q) = nil error, want rejection", name)
			} else if !strings.Contains(err.Error(), "invalid nats context name") {
				t.Errorf("Connect(%q) error = %v, want invalid-name rejection", name, err)
			}

			if err := Probe(t.Context(), name); err == nil {
				t.Errorf("Probe(%q) = nil error, want rejection", name)
			} else if !strings.Contains(err.Error(), "invalid nats context name") {
				t.Errorf("Probe(%q) error = %v, want invalid-name rejection", name, err)
			}

			if _, err := APIPrefix(name); err == nil {
				t.Errorf("APIPrefix(%q) = nil error, want rejection", name)
			}
		})
	}
}

// TestValidateNameAcceptsRealNames keeps the validation from being so strict
// it rejects the names operators actually use (for example prod-js-a).
func TestValidateNameAcceptsRealNames(t *testing.T) {
	for _, name := range []string{"prod-js-a", "prod-js-c", "local", "dev_1.2"} {
		if err := validateName(name); err != nil {
			t.Errorf("validateName(%q) = %v, want accepted", name, err)
		}
	}
}

// Contexts are read from $XDG_CONFIG_HOME/nats/context, as natscli reads
// them, and the user/password in the file reach the server.
func TestConnectUsesXDGContext(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)

	srv := startServer(t)
	writeContext(t, xdg, "local", map[string]any{"url": srv.ClientURL(), "user": "ops", "password": "s3cret"})
	writeContext(t, xdg, "wrong", map[string]any{"url": srv.ClientURL(), "user": "ops", "password": "nope"})

	nc, err := Connect(t.Context(), "local")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer nc.Close()

	if nc.Name != "local" {
		t.Errorf("Name = %q, want local", nc.Name)
	}

	mgr, err := nc.Manager()
	if err != nil {
		t.Fatalf("Manager: %v", err)
	}

	if _, err := mgr.StreamNames(nil); err != nil {
		t.Errorf("StreamNames through the context's manager: %v", err)
	}

	if err := Probe(t.Context(), "local"); err != nil {
		t.Errorf("Probe(local) = %v, want reachable", err)
	}

	if err := Probe(t.Context(), "wrong"); err == nil {
		t.Error("Probe(wrong) = nil, want an authorization failure")
	}

	if _, err := Connect(t.Context(), "missing"); err == nil {
		t.Error("Connect(missing) = nil, want not-found error")
	}
}

// A cancelled ctx fails before any dial.
func TestConnectHonoursCancelledContext(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)

	srv := startServer(t)
	writeContext(t, xdg, "local", map[string]any{"url": srv.ClientURL(), "user": "ops", "password": "s3cret"})

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := Connect(ctx, "local"); err == nil {
		t.Fatal("Connect with a cancelled ctx = nil error")
	}
}

// natscli's nkey field is a path to a seed file, not the seed itself, and TLS
// files are honoured: a context pointing at files that do not exist must fail
// on those files rather than being silently ignored.
func TestConnectHonoursNkeyAndTLSFiles(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)

	srv := startServer(t)
	missing := filepath.Join(t.TempDir(), "absent")

	writeContext(t, xdg, "nkey", map[string]any{"url": srv.ClientURL(), "nkey": missing + ".nk"})
	writeContext(t, xdg, "tls", map[string]any{
		"url": srv.ClientURL(), "user": "ops", "password": "s3cret",
		"tls_cert": missing + ".crt", "tls_key": missing + ".key", "ca": missing + ".ca",
	})

	for _, name := range []string{"nkey", "tls"} {
		if _, err := Connect(t.Context(), name); err == nil {
			t.Errorf("Connect(%s) = nil error, want the missing file reported", name)
		}
	}
}

func TestAPIPrefix(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)

	writeContext(t, xdg, "plain", map[string]any{"url": "nats://127.0.0.1:4222"})
	writeContext(t, xdg, "prefixed", map[string]any{"url": "nats://127.0.0.1:4222", "jetstream_api_prefix": "$JS.hub.API"})
	writeContext(t, xdg, "domain", map[string]any{"url": "nats://127.0.0.1:4222", "jetstream_domain": "leaf"})

	cases := map[string]string{"plain": "$JS.API", "prefixed": "$JS.hub.API", "domain": "$JS.leaf.API"}

	for name, want := range cases {
		got, err := APIPrefix(name)
		if err != nil {
			t.Errorf("APIPrefix(%s): %v", name, err)

			continue
		}

		if got != want {
			t.Errorf("APIPrefix(%s) = %q, want %q", name, got, want)
		}
	}
}

func TestListSortedWithoutSecrets(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)

	writeContext(t, xdg, "zeta", map[string]any{"url": "nats://z:4222", "user": "zu", "password": "zp"})
	writeContext(t, xdg, "alpha", map[string]any{"url": "nats://a:4222", "user": "au"})

	infos, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	if len(infos) != 2 || infos[0].Name != "alpha" || infos[1].Name != "zeta" {
		t.Fatalf("List = %+v, want alpha then zeta", infos)
	}

	if infos[1].URL != "nats://z:4222" || infos[1].User != "zu" {
		t.Errorf("zeta = %+v, want its url and user", infos[1])
	}
}

func TestListWithoutContexts(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	infos, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	if len(infos) != 0 {
		t.Errorf("List = %+v, want none", infos)
	}
}
