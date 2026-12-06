// Package manifest defines the hand-editable YAML document that mediates
// between `cheshmhayash consumer scan` and `cheshmhayash consumer apply`.
//
// A manifest is a snapshot of which consumers a scan judged stale, with
// enough metadata for apply to re-verify before acting. Operators can edit
// it (delete rows, set skip: true, add a reason) before running apply.
package manifest

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"
)

// Version is the manifest schema tag. Bump when fields change incompatibly.
const Version = "cheshmhayash/v1"

// Manifest is the top-level document.
type Manifest struct {
	Version     string    `yaml:"version"`
	GeneratedAt time.Time `yaml:"generated_at"`
	GeneratedBy string    `yaml:"generated_by,omitempty"`
	Scan        ScanInfo  `yaml:"scan"`
	Entries     []Entry   `yaml:"entries"`
}

// ScanInfo records the inputs that produced this manifest, so apply can
// reason about what "stale" meant when the snapshot was taken.
type ScanInfo struct {
	Context     string        `yaml:"context"`
	PeerContext string        `yaml:"peer_context,omitempty"`
	Stream      string        `yaml:"stream,omitempty"`
	MinPending  int64         `yaml:"min_pending,omitempty"`
	MinIdle     time.Duration `yaml:"min_idle,omitempty"`
}

// Entry is a single consumer marked for deletion. Skip is the operator
// hand-edit hook — set it to keep the row in the manifest but exclude it
// from apply.
type Entry struct {
	Cluster    string        `yaml:"cluster"`
	Stream     string        `yaml:"stream"`
	Consumer   string        `yaml:"consumer"`
	Status     string        `yaml:"status"`
	PeerStatus string        `yaml:"peer_status,omitempty"`
	NumPending int64         `yaml:"num_pending"`
	Idle       time.Duration `yaml:"idle,omitempty"`
	LastAck    time.Time     `yaml:"last_ack,omitempty"`
	Reason     string        `yaml:"reason,omitempty"`
	Skip       bool          `yaml:"skip,omitempty"`
}

// Read parses a YAML manifest from path.
func Read(path string) (*Manifest, error) {
	b, err := os.ReadFile(path) //nolint:gosec // manifest path is supplied by the operator
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", path, err)
	}

	return parse(b, path)
}

// ReadFrom parses a YAML manifest from r, for piping a manifest straight into
// apply (e.g. from a chat bot) without staging it on disk first.
func ReadFrom(r io.Reader) (*Manifest, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read manifest from stdin: %w", err)
	}

	return parse(b, "stdin")
}

// parse unmarshals manifest bytes and validates the schema version. source is
// used only to label errors (a path or "stdin").
func parse(b []byte, source string) (*Manifest, error) {
	var m Manifest
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", source, err)
	}

	if m.Version != Version {
		return nil, fmt.Errorf("unsupported manifest version %q in %s (want %q)", m.Version, source, Version)
	}

	return &m, nil
}

// Write serializes the manifest to path. Refuses to overwrite an existing
// file unless force is true — apply produces no backup of the previous
// manifest, so a careless re-run shouldn't be able to clobber edits.
//
// The write is atomic: the YAML goes to a temporary file in the same
// directory, is synced to disk, and only then takes the name path (rename
// when force is set, a hard link otherwise, which fails if path exists). A
// crash or a full disk leaves either the old file or the new one, never a
// truncated manifest, and two writers cannot both win the no-overwrite check.
func (m *Manifest) Write(path string, force bool) error {
	b, err := yaml.Marshal(m)
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}

	dir := filepath.Dir(path)

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("write manifest %s: %w", path, err)
	}

	tmpName := tmp.Name()
	// The temporary name is gone after a rename and redundant after a link;
	// removing it is a no-op in the first case and the cleanup in the others.
	defer func() { _ = os.Remove(tmpName) }()

	if err := writeSynced(tmp, b); err != nil {
		return fmt.Errorf("write manifest %s: %w", path, err)
	}

	if force {
		err = os.Rename(tmpName, path)
	} else {
		err = os.Link(tmpName, path)
	}

	switch {
	case errors.Is(err, fs.ErrExist):
		return fmt.Errorf("%s already exists (use --force to overwrite)", path)
	case err != nil:
		return fmt.Errorf("write manifest %s: %w", path, err)
	}

	syncDir(dir)

	return nil
}

// writeSynced writes b to f, syncs it to disk and closes it. CreateTemp
// already made f 0600, which is what a manifest wants.
func writeSynced(f *os.File, b []byte) error {
	if _, err := f.Write(b); err != nil {
		_ = f.Close()

		return err
	}

	if err := f.Sync(); err != nil {
		_ = f.Close()

		return err
	}

	return f.Close()
}

// syncDir makes the new directory entry durable. Best effort: some
// platforms and file systems cannot sync a directory, and the data itself
// is already synced.
func syncDir(dir string) {
	d, err := os.Open(dir) //nolint:gosec // dir is the parent of the operator-supplied manifest path
	if err != nil {
		return
	}

	_ = d.Sync()
	_ = d.Close()
}
