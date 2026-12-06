// Package store persists manifests so the HTTP listener and slash-command
// handler can refer back to them by ID. Each implementation is selected by
// URL scheme:
//
//	file:///var/lib/cheshmhayash/manifests  — local filesystem (default)
//	s3://bucket/prefix                — planned
//
// The Store contract is intentionally small. Manifests are versioned by
// the manifest package itself; the store does not interpret contents.
package store

import (
	"context"
	"errors"
	"fmt"
	neturl "net/url"

	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
)

// ErrApplied is returned by MarkApplied when the manifest was already
// applied through an approval URL.
var ErrApplied = errors.New("manifest already applied")

// Store persists manifests by an opaque ID assigned by the caller.
// Implementations must be safe for concurrent use.
//
// The applied marker makes an approval URL single-use: MarkApplied claims a
// manifest atomically before it is applied, so two clicks on one URL apply
// it at most once. Put and Delete clear the marker.
type Store interface {
	Put(ctx context.Context, id string, m *manifest.Manifest) error
	Get(ctx context.Context, id string) (*manifest.Manifest, error)
	List(ctx context.Context) ([]string, error)
	Delete(ctx context.Context, id string) error
	// MarkApplied records that id is applied. It returns ErrApplied when
	// the marker already exists.
	MarkApplied(ctx context.Context, id string) error
	// Applied reports whether id carries the applied marker.
	Applied(ctx context.Context, id string) (bool, error)
	// UnmarkApplied removes the marker, so an apply that changed nothing
	// can be retried. Removing an absent marker is not an error.
	UnmarkApplied(ctx context.Context, id string) error
	Name() string
}

// Dial parses url and returns the Store implementation that matches the
// scheme.
func Dial(url string) (Store, error) {
	u, err := neturl.Parse(url)
	if err != nil {
		return nil, fmt.Errorf("parse store url %q: %w", url, err)
	}

	switch u.Scheme {
	case "file":
		return NewFile(u.Path)
	default:
		return nil, fmt.Errorf("store scheme %q is not registered (try file:///path)", u.Scheme)
	}
}
