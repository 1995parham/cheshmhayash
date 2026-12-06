package manifest

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestManifestRoundTrip(t *testing.T) {
	original := &Manifest{
		Version:     Version,
		GeneratedAt: time.Date(2026, 5, 22, 10, 0, 0, 0, time.UTC),
		GeneratedBy: "cheshmhayash test",
		Scan: ScanInfo{
			Context:     "prod-js-a",
			PeerContext: "prod-js-b",
			MinPending:  10000,
			MinIdle:     24 * time.Hour,
		},
		Entries: []Entry{
			{
				Cluster:    "prod-js-a",
				Stream:     "rides",
				Consumer:   "gabriel-ride-active-group_ride_accepted",
				Status:     "STALE",
				PeerStatus: "ABSENT",
				NumPending: 317252,
				Idle:       216 * time.Hour,
				LastAck:    time.Date(2026, 5, 12, 19, 48, 22, 0, time.UTC),
				Reason:     "stale since may 12 upgrade",
			},
			{
				Cluster:    "prod-js-a",
				Stream:     "rides",
				Consumer:   "intercity-eu-1-ride-accepted",
				Status:     "STALE",
				PeerStatus: "ABSENT",
				NumPending: 317259,
				Idle:       216 * time.Hour,
				Skip:       true,
				Reason:     "kept for audit, owner not reached yet",
			},
		},
	}

	dir := t.TempDir()

	path := filepath.Join(dir, "manifest.yaml")
	if err := original.Write(path, false); err != nil {
		t.Fatalf("Write: %v", err)
	}

	round, err := Read(path)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	if !reflect.DeepEqual(original, round) {
		t.Fatalf("round trip mismatch:\noriginal: %+v\nround:    %+v", original, round)
	}
}

func TestWriteRefusesToOverwriteByDefault(t *testing.T) {
	dir := t.TempDir()

	path := filepath.Join(dir, "manifest.yaml")
	if err := os.WriteFile(path, []byte("existing\n"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}

	m := &Manifest{Version: Version, GeneratedAt: time.Now()}
	if err := m.Write(path, false); err == nil {
		t.Fatal("expected refusal, got nil")
	}

	b, err := os.ReadFile(path) //nolint:gosec // path is test-controlled
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if string(b) != "existing\n" {
		t.Fatalf("refused write still changed the file: %q", b)
	}

	if err := m.Write(path, true); err != nil {
		t.Fatalf("force should succeed: %v", err)
	}

	if _, err := Read(path); err != nil {
		t.Fatalf("forced write is not a readable manifest: %v", err)
	}
}

// Write leaves no temporary file behind, on success or on refusal, and the
// manifest it writes is private to its owner.
func TestWriteLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "manifest.yaml")
	m := &Manifest{Version: Version, GeneratedAt: time.Now()}

	if err := m.Write(path, false); err != nil {
		t.Fatalf("first write: %v", err)
	}

	if err := m.Write(path, false); err == nil {
		t.Fatal("second write without force = nil error, want refusal")
	}

	if err := m.Write(path, true); err != nil {
		t.Fatalf("forced write: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}

	if len(entries) != 1 || entries[0].Name() != "manifest.yaml" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}

		t.Fatalf("directory holds %v, want only manifest.yaml", names)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}

	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode = %o, want 600", perm)
	}
}

// Of many writers racing to create the same manifest without force, exactly
// one wins: the no-overwrite check and the write are one step.
func TestWriteNoOverwriteIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.yaml")

	const writers = 16

	var (
		wg   sync.WaitGroup
		wins atomic.Int32
	)

	for i := range writers {
		wg.Go(func() {
			m := &Manifest{Version: Version, GeneratedAt: time.Now(), GeneratedBy: strconv.Itoa(i)}
			if m.Write(path, false) == nil {
				wins.Add(1)
			}
		})
	}

	wg.Wait()

	if got := wins.Load(); got != 1 {
		t.Fatalf("%d writers succeeded, want exactly 1", got)
	}
}

func TestReadFromParsesStdin(t *testing.T) {
	doc := "version: " + Version + "\n" +
		"generated_at: 2026-05-22T10:00:00Z\n" +
		"scan:\n  context: prod-js-a\n" +
		"entries:\n" +
		"  - cluster: prod-js-a\n" +
		"    stream: rides\n" +
		"    consumer: stale-group\n" +
		"    status: STALE\n" +
		"    num_pending: 42\n"

	m, err := ReadFrom(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("ReadFrom: %v", err)
	}

	if len(m.Entries) != 1 || m.Entries[0].Consumer != "stale-group" {
		t.Fatalf("unexpected entries: %+v", m.Entries)
	}
}

func TestReadFromRejectsUnknownVersion(t *testing.T) {
	doc := "version: bogus/v9\ngenerated_at: 2026-05-22T00:00:00Z\nscan:\n  context: x\nentries: []\n"

	_, err := ReadFrom(strings.NewReader(doc))
	if err == nil {
		t.Fatal("expected version error, got nil")
	}

	if !strings.Contains(err.Error(), "stdin") {
		t.Errorf("error should name the source: %v", err)
	}
}

func TestReadRejectsUnknownVersion(t *testing.T) {
	dir := t.TempDir()

	path := filepath.Join(dir, "manifest.yaml")
	if err := os.WriteFile(path, []byte("version: bogus/v9\ngenerated_at: 2026-05-22T00:00:00Z\nscan:\n  context: x\nentries: []\n"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := Read(path); err == nil {
		t.Fatal("expected version error, got nil")
	}
}
