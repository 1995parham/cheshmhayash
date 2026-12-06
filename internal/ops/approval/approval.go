// Package approval signs and verifies the tokens in the bot's approval and
// manifest-viewer URLs. It is the one place that knows the token format, so
// the HTTP listener (which verifies) and the chat commands and schedules
// (which build URLs) cannot drift apart.
//
// A token is "<expiry>.<mac>": expiry is a Unix time in seconds and mac is
// the base64url HMAC-SHA256, under the bot's signing_key, of the purpose,
// the manifest ID, the SHA-256 of the manifest content and the expiry. A
// token therefore authorises one purpose on one manifest as it was when the
// token was signed, until it expires. Single use is not part of the token:
// the listener records an applied manifest in the store.
package approval

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	neturl "net/url"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/1995parham/cheshmhayash/internal/ops/infra/store"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
)

// DefaultTTL is how long a token stays valid when bot.approval_ttl is unset.
const DefaultTTL = 24 * time.Hour

// macDomain separates these MACs from any other use of the signing key.
const macDomain = "cheshmhayash-approval-v2"

// Purpose names what a token allows. A token signed for one purpose is
// refused for another, so a viewer link cannot approve a manifest.
type Purpose string

const (
	// Approve allows GET (preview) and POST (apply) on /approve/{id}.
	Approve Purpose = "approve"
	// View allows GET on /manifest/{id}.
	View Purpose = "view"
)

var (
	// ErrInvalid means the token is malformed, signed with another key or
	// for another purpose or manifest ID, or the manifest changed since the
	// token was signed.
	ErrInvalid = errors.New("invalid token or manifest changed since signing")
	// ErrExpired means the token was genuine but its expiry has passed.
	ErrExpired = errors.New("token expired")
)

// Signer signs and verifies tokens with one key and one lifetime.
type Signer struct {
	key []byte
	ttl time.Duration
	now func() time.Time
}

// NewSigner returns a Signer for key, or nil when key is empty (approval is
// disabled). A ttl of zero or less means DefaultTTL.
func NewSigner(key string, ttl time.Duration) *Signer {
	if key == "" {
		return nil
	}

	if ttl <= 0 {
		ttl = DefaultTTL
	}

	return &Signer{key: []byte(key), ttl: ttl, now: time.Now}
}

// TTL is how long a token from Sign stays valid.
func (s *Signer) TTL() time.Duration { return s.ttl }

// Digest is the SHA-256 of the manifest's YAML encoding, the format the
// store keeps it in. Hash the manifest as the store returns it, so the
// signer and the verifier encode the same values.
func Digest(m *manifest.Manifest) (string, error) {
	b, err := yaml.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("encode manifest: %w", err)
	}

	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:]), nil
}

// Sign returns a token for purpose on manifest id with content m that
// expires TTL from now.
func (s *Signer) Sign(p Purpose, id string, m *manifest.Manifest) (string, error) {
	digest, err := Digest(m)
	if err != nil {
		return "", err
	}

	exp := s.now().Add(s.ttl).Unix()

	return strconv.FormatInt(exp, 10) + "." + s.mac(p, id, digest, exp), nil
}

// Verify checks token for purpose on manifest id with its current content m.
// It returns ErrInvalid or ErrExpired when the token must be refused. The
// MAC is checked before the expiry, so ErrExpired is only returned for a
// token this key really signed.
func (s *Signer) Verify(p Purpose, id string, m *manifest.Manifest, token string) error {
	expStr, mac, ok := strings.Cut(token, ".")
	if !ok {
		return ErrInvalid
	}

	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil {
		return ErrInvalid
	}

	digest, err := Digest(m)
	if err != nil {
		return err
	}

	if !hmac.Equal([]byte(mac), []byte(s.mac(p, id, digest, exp))) {
		return ErrInvalid
	}

	if !s.now().Before(time.Unix(exp, 0)) {
		return ErrExpired
	}

	return nil
}

func (s *Signer) mac(p Purpose, id, digest string, exp int64) string {
	h := hmac.New(sha256.New, s.key)
	// NUL separators: none of the fields can contain one (IDs pass
	// store.ValidID, the digest is hex, the expiry is decimal).
	h.Write([]byte(macDomain + "\x00" + string(p) + "\x00" + id + "\x00" + digest + "\x00" + strconv.FormatInt(exp, 10)))

	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// Links are the signed URLs for one stored manifest.
type Links struct {
	// Approve is base/approve/{id}?token=… (preview with GET, apply with POST).
	Approve string
	// View is base/manifest/{id}?token=… (the manifest as YAML).
	View string
}

// Links reads manifest id back from st and signs both URLs under base. It
// signs the stored copy, not the caller's in-memory one, because the
// listener verifies against the stored copy.
func (s *Signer) Links(ctx context.Context, st store.Store, base, id string) (Links, error) {
	m, err := st.Get(ctx, id)
	if err != nil {
		return Links{}, fmt.Errorf("read manifest %s: %w", id, err)
	}

	approve, err := s.Sign(Approve, id, m)
	if err != nil {
		return Links{}, err
	}

	view, err := s.Sign(View, id, m)
	if err != nil {
		return Links{}, err
	}

	base = strings.TrimSuffix(base, "/")
	escaped := neturl.PathEscape(id)

	return Links{
		Approve: base + "/approve/" + escaped + "?token=" + neturl.QueryEscape(approve),
		View:    base + "/manifest/" + escaped + "?token=" + neturl.QueryEscape(view),
	}, nil
}
