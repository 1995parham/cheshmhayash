package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
)

// validID restricts manifest IDs to a safe shape: lowercase letters, digits,
// dashes, underscores, and dots. No path separators, no leading dots
// (avoids hidden files and parent traversal).
var validID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

// ValidID reports whether id is a well-formed manifest ID: the same safe
// shape the file store enforces (alphanumerics plus dot/dash/underscore, no
// path separators or leading dot). HTTP handlers use it to reject malformed
// IDs before echoing them back in a response or building a path.
func ValidID(id string) bool {
	return validID.MatchString(id)
}

const manifestExt = ".yaml"

// File stores manifests as <dir>/<id>.yaml.
type File struct {
	Dir string
	mu  sync.Mutex
}

// NewFile creates the directory if it does not exist.
func NewFile(dir string) (*File, error) {
	if dir == "" {
		return nil, errors.New("file store: empty directory")
	}

	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", dir, err)
	}

	return &File{Dir: dir}, nil
}

// Name implements Store.
func (f *File) Name() string { return "file://" + f.Dir }

func (f *File) path(id string) (string, error) {
	if !ValidID(id) {
		return "", fmt.Errorf("invalid manifest id %q (allowed: [a-zA-Z0-9][a-zA-Z0-9._-]+)", id)
	}

	return filepath.Join(f.Dir, id+manifestExt), nil
}

// Put implements Store.
func (f *File) Put(_ context.Context, id string, m *manifest.Manifest) error {
	path, err := f.path(id)
	if err != nil {
		return err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	return m.Write(path, true)
}

// Get implements Store.
func (f *File) Get(_ context.Context, id string) (*manifest.Manifest, error) {
	path, err := f.path(id)
	if err != nil {
		return nil, err
	}

	return manifest.Read(path)
}

// Delete implements Store.
func (f *File) Delete(_ context.Context, id string) error {
	path, err := f.path(id)
	if err != nil {
		return err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", path, err)
	}

	return nil
}

// List implements Store.
func (f *File) List(_ context.Context) ([]string, error) {
	entries, err := os.ReadDir(f.Dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", f.Dir, err)
	}

	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}

		name := e.Name()
		if !strings.HasSuffix(name, manifestExt) {
			continue
		}

		ids = append(ids, strings.TrimSuffix(name, manifestExt))
	}

	slices.Sort(ids)

	return ids, nil
}
