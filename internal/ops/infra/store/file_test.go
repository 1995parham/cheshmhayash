package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
)

func sampleManifest() *manifest.Manifest {
	return &manifest.Manifest{
		Version:     manifest.Version,
		GeneratedAt: time.Date(2026, 5, 22, 10, 0, 0, 0, time.UTC),
		Scan:        manifest.ScanInfo{Context: "prod-js-a"},
		Entries: []manifest.Entry{{
			Cluster:    "prod-js-a",
			Stream:     "rides",
			Consumer:   "stale-consumer",
			Status:     "STALE",
			NumPending: 1000,
		}},
	}
}

func TestFileRoundTrip(t *testing.T) {
	dir := t.TempDir()

	s, err := NewFile(dir)
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	ctx := context.Background()

	original := sampleManifest()
	if err := s.Put(ctx, "m-1", original); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got, err := s.Get(ctx, "m-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if !reflect.DeepEqual(original, got) {
		t.Fatalf("round trip mismatch:\noriginal: %+v\ngot:      %+v", original, got)
	}
}

// Put replaces a manifest atomically (manifest.Write's temp file and
// rename), and a temporary file left by a crash is not listed as a manifest.
func TestFilePutReplacesAndListSkipsTempFiles(t *testing.T) {
	dir := t.TempDir()

	s, err := NewFile(dir)
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	ctx := t.Context()

	if err := s.Put(ctx, "m-1", sampleManifest()); err != nil {
		t.Fatalf("Put: %v", err)
	}

	updated := sampleManifest()
	updated.Entries[0].Skip = true

	if err := s.Put(ctx, "m-1", updated); err != nil {
		t.Fatalf("second Put: %v", err)
	}

	got, err := s.Get(ctx, "m-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if !got.Entries[0].Skip {
		t.Error("second Put did not replace the manifest")
	}

	if err := os.WriteFile(filepath.Join(dir, ".m-2.yaml.123.tmp"), []byte("partial"), 0o600); err != nil {
		t.Fatalf("seed temp file: %v", err)
	}

	ids, err := s.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	if !reflect.DeepEqual(ids, []string{"m-1"}) {
		t.Errorf("List = %v, want [m-1]", ids)
	}
}

func TestFileList(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewFile(dir)

	ctx := context.Background()
	for _, id := range []string{"alpha", "bravo", "charlie"} {
		if err := s.Put(ctx, id, sampleManifest()); err != nil {
			t.Fatalf("Put %s: %v", id, err)
		}
	}

	ids, err := s.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	want := []string{"alpha", "bravo", "charlie"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("List=%v want %v", ids, want)
	}
}

func TestFileDelete(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewFile(dir)

	ctx := context.Background()
	if err := s.Put(ctx, "m-1", sampleManifest()); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if err := s.Delete(ctx, "m-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if _, err := s.Get(ctx, "m-1"); err == nil {
		t.Fatal("Get should fail after Delete")
	}
	// Delete of missing id is not an error.
	if err := s.Delete(ctx, "missing"); err != nil {
		t.Fatalf("Delete missing should be a no-op, got: %v", err)
	}
}

func TestFileRejectsPathTraversal(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewFile(dir)
	ctx := context.Background()

	bad := []string{
		"../etc/passwd",
		"/absolute",
		".hidden",
		"with/slash",
		"",
	}
	for _, id := range bad {
		if err := s.Put(ctx, id, sampleManifest()); err == nil {
			t.Errorf("Put(%q) should have failed", id)
		}
	}
}

func TestDialFile(t *testing.T) {
	dir := t.TempDir()

	s, err := Dial("file://" + dir)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}

	if !reflect.DeepEqual(s.Name(), "file://"+dir) {
		t.Errorf("Name=%q want file://%s", s.Name(), dir)
	}
}

func TestDialUnknownScheme(t *testing.T) {
	if _, err := Dial("bogus://x"); err == nil {
		t.Fatal("expected error for unknown scheme")
	}
}

func TestFileAppliedMarker(t *testing.T) {
	s, err := NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	ctx := context.Background()
	if err := s.Put(ctx, "m-1", sampleManifest()); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if applied, err := s.Applied(ctx, "m-1"); err != nil || applied {
		t.Fatalf("Applied before mark = %v, %v; want false, nil", applied, err)
	}

	if err := s.MarkApplied(ctx, "m-1"); err != nil {
		t.Fatalf("MarkApplied: %v", err)
	}

	if err := s.MarkApplied(ctx, "m-1"); !errors.Is(err, ErrApplied) {
		t.Fatalf("second MarkApplied = %v; want ErrApplied", err)
	}

	if applied, err := s.Applied(ctx, "m-1"); err != nil || !applied {
		t.Fatalf("Applied after mark = %v, %v; want true, nil", applied, err)
	}

	ids, err := s.List(ctx)
	if err != nil || !reflect.DeepEqual(ids, []string{"m-1"}) {
		t.Fatalf("List = %v, %v; the marker must not be listed", ids, err)
	}

	if err := s.UnmarkApplied(ctx, "m-1"); err != nil {
		t.Fatalf("UnmarkApplied: %v", err)
	}

	if err := s.MarkApplied(ctx, "m-1"); err != nil {
		t.Fatalf("MarkApplied after unmark: %v", err)
	}

	// Put of a new manifest under the same ID clears the marker.
	if err := s.Put(ctx, "m-1", sampleManifest()); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if applied, _ := s.Applied(ctx, "m-1"); applied {
		t.Fatal("Put must clear the applied marker")
	}

	if err := s.MarkApplied(ctx, "m-1"); err != nil {
		t.Fatalf("MarkApplied: %v", err)
	}

	if err := s.Delete(ctx, "m-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if applied, _ := s.Applied(ctx, "m-1"); applied {
		t.Fatal("Delete must clear the applied marker")
	}
}
