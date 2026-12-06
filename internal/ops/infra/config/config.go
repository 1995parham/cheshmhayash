// Package config loads cheshmhayash's configuration from a YAML file and
// environment variables, layered in that order.
//
// File: ~/.config/cheshmhayash/ops.yaml (override with --ops-config or
// CHESHMHAYASH_OPS_CONFIG); ~/.config/natsie/config.yaml is read when it is
// the only one present.
// Env:  any variable prefixed CHESHMHAYASH_OPS_, with double-underscore as the section
// separator so single underscores can appear inside field names. For example
//
//	CHESHMHAYASH_OPS_DEFAULTS__MIN_PENDING=10000
//	sets defaults.min_pending to 10000.
//
// Command-line flags are applied on top of this in the calling command (urfave
// CLI v3 manages flag state on the *cli.Command itself, so we layer it there
// rather than via a koanf flag provider).
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"

	"github.com/1995parham/cheshmhayash/internal/ops/approval"
	"github.com/1995parham/cheshmhayash/internal/ops/protect"
)

const envPrefix = "CHESHMHAYASH_OPS_"

// Config is the whole operations configuration: scan defaults, NATS
// context topology, protection rules and the bot.
type Config struct {
	Defaults Defaults                  `koanf:"defaults"`
	Contexts map[string]ContextOptions `koanf:"contexts"`
	// Protect lists consumers cheshmhayash must never delete because another
	// system owns their lifecycle. It applies to every deletion path —
	// CLI apply, bot auto-delete, and signed approvals alike.
	Protect protect.Config `koanf:"protect"`
	Bot     Bot            `koanf:"bot"`
}

// Defaults are the scan thresholds and output format used when a flag is
// not given.
type Defaults struct {
	MinPending int64         `koanf:"min_pending"`
	MinIdle    time.Duration `koanf:"min_idle"`
	Format     string        `koanf:"format"`
}

// ContextOptions lets the user pre-declare cluster topology so the bot does
// not need a --peer-context flag on every invocation.
type ContextOptions struct {
	Peer string `koanf:"peer"`
}

// Bot holds everything `cheshmhayash bot serve` needs to run unattended. Each
// schedule produces manifests, the store persists them, the notify list
// announces them, and the HTTP listener exposes them.
type Bot struct {
	Schedules []Schedule `koanf:"schedules"`
	// Timezone is the IANA zone (e.g. Asia/Tehran) every schedule's cron
	// spec is read in. Empty means UTC, whatever the host's zone is.
	Timezone string   `koanf:"timezone"`
	Notify   []string `koanf:"notify"`
	Owners   []Owner  `koanf:"owners"`
	Store    string   `koanf:"store"`
	AuditLog string   `koanf:"audit_log"`
	HTTP     HTTP     `koanf:"http"`
	// SigningKey is the HMAC key of the signed approval and manifest
	// URLs. Empty disables /approve and /manifest.
	SigningKey string `koanf:"signing_key"`
	// SlashToken is the token the chat platform sends with each slash
	// command. Empty falls back to SigningKey, with a warning at start.
	SlashToken string `koanf:"slash_token"`
	// ApprovalTTL is how long a signed URL stays valid (default 24h).
	ApprovalTTL time.Duration `koanf:"approval_ttl"`
	Mattermost  Mattermost    `koanf:"mattermost"`
}

// Mattermost is the pull-mode listener block: cheshmhayash opens a WebSocket
// to Server using a bot-account token, listens for posts in Channel on
// Team, and reacts to messages starting with Trigger. Leave Enabled
// false (or omit the block entirely) to run with push-mode only.
//
// Token may be supplied directly or via TokenFile; the file path takes
// priority so the secret can live in a mounted Kubernetes Secret rather
// than in env/yaml.
type Mattermost struct {
	Enabled   bool   `koanf:"enabled"`
	Server    string `koanf:"server"`
	Token     string `koanf:"token"`
	TokenFile string `koanf:"token_file"`
	Team      string `koanf:"team"`
	Channel   string `koanf:"channel"`
	Trigger   string `koanf:"trigger"`
}

// Owner routes a subset of manifest entries to a team-specific notify list.
// An entry matches an owner if its stream appears in Streams (exact match)
// or its consumer name starts with one of ConsumerPrefix. Matching is
// first-hit, evaluated in the order the owners appear in config.
type Owner struct {
	Name           string   `koanf:"name"`
	Streams        []string `koanf:"streams"`
	ConsumerPrefix []string `koanf:"consumer_prefix"`
	Notify         []string `koanf:"notify"`
}

// Schedule kinds. An empty Kind is treated as KindConsumerStale so existing
// configs keep working without change.
const (
	// KindConsumerStale scans a stream's consumers and reports the stale
	// ones as a cleanup manifest (the original, approval-gated flow).
	KindConsumerStale = "consumer-stale"
	// KindStreamUnlimited reports streams with no retention limit. It is a
	// notify-only report — no manifest, no approval, nothing is deleted.
	KindStreamUnlimited = "stream-unlimited"
	// KindPeerCheck reports ghost peers (offline in every Raft group, leading
	// none). Notify-only — cheshmhayash never evicts a peer itself.
	KindPeerCheck = "peer-check"
	// KindStreamReport reports under-replicated (R<2) streams with a
	// placement-skew summary. Notify-only — fixing replication is a human
	// stream edit, not a cheshmhayash action.
	KindStreamReport = "stream-report"
)

// Schedule is one recurring scan. Cron uses standard 5-field syntax
// (or @daily/@hourly/etc.). Kind selects what the schedule does; the
// consumer-stale fields (Stream/MinPending/MinIdle/PeerContext) are
// ignored by kinds that don't use them.
type Schedule struct {
	Name        string        `koanf:"name"`
	Cron        string        `koanf:"cron"`
	Kind        string        `koanf:"kind"`
	Context     string        `koanf:"context"`
	PeerContext string        `koanf:"peer_context"`
	Stream      string        `koanf:"stream"`
	MinPending  int64         `koanf:"min_pending"`
	MinIdle     time.Duration `koanf:"min_idle"`
	// AutoDelete turns this schedule from propose-and-wait into
	// scan-and-delete: stale consumers are deleted on the spot instead of
	// being written to a manifest and announced with an approval link.
	// Re-verification and protection still run at delete time. Only
	// meaningful for KindConsumerStale.
	AutoDelete bool `koanf:"auto_delete"`
}

// HTTP configures the bot's listener used for the manifest viewer,
// slash-command webhook, and approval URLs.
type HTTP struct {
	Listen  string `koanf:"listen"`
	BaseURL string `koanf:"base_url"`
}

// Load reads the config file (if it exists) and overlays environment variables.
// An absent file is not an error — defaults stand in.
func Load(path string) (*Config, error) {
	if path == "" {
		path = defaultPath()
	}

	k := koanf.New(".")

	if path != "" {
		if err := k.Load(file.Provider(path), yaml.Parser()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("load %s: %w", path, err)
		}
	}

	envProvider := env.Provider(".", env.Opt{
		Prefix: envPrefix,
		TransformFunc: func(key, val string) (string, any) {
			base := strings.ToLower(strings.TrimPrefix(key, envPrefix))

			return strings.ReplaceAll(base, "__", "."), val
		},
	})
	if err := k.Load(envProvider, nil); err != nil {
		return nil, fmt.Errorf("load env: %w", err)
	}

	cfg := &Config{
		Defaults: Defaults{
			MinIdle: 24 * time.Hour,
			Format:  "tsv",
		},
		Bot: Bot{
			ApprovalTTL: approval.DefaultTTL,
		},
	}
	if err := k.Unmarshal("", cfg); err != nil {
		return nil, fmt.Errorf("unmarshal: %w", err)
	}

	return cfg, nil
}

func defaultPath() string {
	if p := os.Getenv("CHESHMHAYASH_OPS_CONFIG"); p != "" {
		return p
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	path := filepath.Join(home, ".config", "cheshmhayash", "ops.yaml")
	// natsie, which these commands came from, kept its file here; read it
	// when the new file does not exist yet.
	legacy := filepath.Join(home, ".config", "natsie", "config.yaml")
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Stat(legacy); err == nil {
			return legacy
		}
	}
	return path
}
