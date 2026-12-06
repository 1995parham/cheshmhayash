// Package natsx wraps the NATS client with cheshmhayash's request patterns:
// a single-reply request_json for targeted endpoints and a multi-reply
// discover for PING-style fan-out. Connections are long-lived and reused
// across HTTP handlers via Manager.
package natsx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/config"
)

// Cluster is a live NATS connection plus the operator-configured timeouts
// for this cluster.
type Cluster struct {
	name             string
	url              string
	nc               *nats.Conn
	requestTimeout   time.Duration
	discoveryTimeout time.Duration
	tap              tapLogins
}

// Name is the configured cluster name.
func (c *Cluster) Name() string { return c.name }

// Conn is the live NATS connection for this cluster.
func (c *Cluster) Conn() *nats.Conn { return c.nc }

// RequestTimeout is the per-request deadline for this cluster.
func (c *Cluster) RequestTimeout() time.Duration { return c.requestTimeout }

// DiscoveryTimeout is the multi-responder discovery deadline for this cluster.
func (c *Cluster) DiscoveryTimeout() time.Duration { return c.discoveryTimeout }

// Connect dials a NATS server using the supplied config. The dial
// itself does not block on the server: RetryOnFailedConnect keeps trying
// in the background, so nats.go takes no context here. Connect only
// refuses to start when ctx is already done.
func Connect(ctx context.Context, cfg config.NATS) (*Cluster, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("connect %s: %w", cfg.URL, err)
	}
	opts := append(dialOptions("cheshmhayash/"+cfg.Name, cfg.Name, cfg.RequestTimeout(), cfg.CredsFile, cfg.User, cfg.Password),
		nats.RetryOnFailedConnect(true))

	nc, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", cfg.URL, err)
	}
	return &Cluster{
		name:             cfg.Name,
		url:              cfg.URL,
		nc:               nc,
		requestTimeout:   cfg.RequestTimeout(),
		discoveryTimeout: cfg.DiscoveryTimeout(),
		tap:              newTapLogins(cfg.TapAccounts),
	}, nil
}

// dialOptions are the options of every connection to a cluster: its own
// and the tap accounts'.
func dialOptions(connName, cluster string, timeout time.Duration, creds, user, password string) []nats.Option {
	opts := []nats.Option{
		nats.Name(connName),
		nats.Timeout(timeout),
		nats.MaxReconnects(-1),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			// Surface async errors via the package's slog default. The
			// caller can elevate / filter via the slog handler.
			defaultLogger().Warn("nats async error", "cluster", cluster, "conn", connName, "err", err)
		}),
	}
	if creds != "" {
		opts = append(opts, nats.UserCredentials(creds))
	}
	if user != "" && password != "" {
		opts = append(opts, nats.UserInfo(user, password))
	}
	return opts
}

// Close drains the connection if it's still open, and the tap accounts'
// connections. Safe to call multiple times.
func (c *Cluster) Close() {
	if c == nil || c.nc == nil {
		return
	}
	c.tap.close()
	_ = c.nc.Drain()
}

// Manager holds the named clusters configured at startup.
type Manager struct {
	clusters map[string]*Cluster
}

// NewManager dials every configured cluster and returns a Manager keyed by
// cluster name. It fails if any connection can't be established.
func NewManager(ctx context.Context, cfgs []config.NATS) (*Manager, error) {
	m := &Manager{clusters: make(map[string]*Cluster, len(cfgs))}
	for _, cfg := range cfgs {
		c, err := Connect(ctx, cfg)
		if err != nil {
			m.Close()
			return nil, fmt.Errorf("cluster %s: %w", cfg.Name, err)
		}
		m.clusters[cfg.Name] = c
	}
	return m, nil
}

// Get returns the cluster by name, or nil if not configured.
func (m *Manager) Get(name string) *Cluster { return m.clusters[name] }

// Names returns the configured cluster names, sorted.
func (m *Manager) Names() []string {
	return slices.Sorted(maps.Keys(m.clusters))
}

// Close drains every connection in parallel and waits for all of them.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	var wg sync.WaitGroup
	for _, c := range m.clusters {
		wg.Go(c.Close)
	}
	wg.Wait()
}

// ErrEmptyReply is returned when discover/request gets no replies in the
// allotted window. Callers can choose to surface this differently from
// transport errors.
var ErrEmptyReply = errors.New("no replies within window")

// requestJSON performs a single NATS request and parses the reply as JSON.
// The reply payload is returned as json.RawMessage so handlers can stream
// it back verbatim without re-marshalling. The request ends when ctx ends
// or after the cluster's request timeout, whichever comes first.
func (c *Cluster) requestJSON(ctx context.Context, subject string, payload []byte) (json.RawMessage, error) {
	rctx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	msg, err := c.nc.RequestWithContext(rctx, subject, payload)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", subject, timeoutErr(ctx, err))
	}
	if !json.Valid(msg.Data) {
		return nil, fmt.Errorf("request %s: reply not valid JSON", subject)
	}
	return json.RawMessage(msg.Data), nil
}

// timeoutErr reports the end of the request window as nats.ErrTimeout, as
// nc.Request did, so callers keep telling a slow server (504) from other
// failures. When the caller's own ctx ended, its error is kept.
func timeoutErr(ctx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nats.ErrTimeout
	}
	return err
}

// discover publishes a request and collects every reply that lands on the
// inbox until the discovery window elapses or ctx ends. Replies that
// aren't valid JSON are dropped with a warn log — matches the Rust
// behavior. When ctx ends before the window, the replies so far are
// dropped and ctx's error is returned.
func (c *Cluster) discover(ctx context.Context, subject string, payload []byte, window time.Duration) ([]json.RawMessage, error) {
	inbox := c.nc.NewRespInbox()
	sub, err := c.nc.SubscribeSync(inbox)
	if err != nil {
		return nil, fmt.Errorf("subscribe inbox: %w", err)
	}
	defer func() { _ = sub.Unsubscribe() }()

	if err := c.nc.PublishRequest(subject, inbox, payload); err != nil {
		return nil, fmt.Errorf("publish %s: %w", subject, err)
	}
	if err := c.nc.Flush(); err != nil {
		return nil, fmt.Errorf("flush: %w", err)
	}

	wctx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	var replies []json.RawMessage
	for {
		msg, err := sub.NextMsgWithContext(wctx)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return nil, fmt.Errorf("discover %s: %w", subject, cerr)
			}
			break // window elapsed or sub closed
		}
		if !json.Valid(msg.Data) {
			defaultLogger().Warn("discarding malformed sys reply", "subject", subject)
			continue
		}
		replies = append(replies, json.RawMessage(msg.Data))
	}
	return replies, nil
}
