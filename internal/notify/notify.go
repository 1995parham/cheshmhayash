// Package notify fans out NATS advisory events (stream/consumer
// create/update/delete/leader-elected, plus system-account events) to
// chat webhooks (Slack, Mattermost, Matrix-via-bridge).
//
// All three providers currently accept the same `{"text": "..."}` JSON
// shape — Matrix support assumes a webhook bridge such as matrix-hookshot
// or maubot/webhook that translates Slack-style payloads. Switching to
// native Matrix Client-Server API is a per-provider extension.
//
// Subscriptions are best-effort: if the connection's account lacks
// permission to read `$JS.EVENT.ADVISORY.>` or the bridged
// `$SYS.ACCOUNT.*.JETSTREAM.EVENT.ADVISORY.>` subjects, the failure is
// logged and the manager keeps running. Operators can grant the relevant
// permissions later without changing config.
//
// Each provider has one worker that sends from a bounded queue. The NATS
// callback only queues, so a slow webhook never holds up NATS or the
// other providers; when a queue is full the notification is dropped,
// counted in cheshmhayash_notify_dropped_total and logged at most once
// per dropLogInterval.
package notify

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/metrics"
	"github.com/1995parham/cheshmhayash/internal/natsx"
)

// closeTimeout bounds how long Close waits for the queued and in-flight
// sends before it cancels them.
const closeTimeout = 5 * time.Second

// ProviderConfig is the shape of a single [[notify]] entry.
type ProviderConfig struct {
	Provider string `koanf:"provider"`
	URL      string `koanf:"url"`
	// Slack/Mattermost — optional channel/username overrides.
	Channel  string `koanf:"channel,omitempty"`
	Username string `koanf:"username,omitempty"`
}

// Manager owns the configured providers, their workers and the live
// subscriptions.
type Manager struct {
	log     *slog.Logger
	workers []*worker

	// cancel ends the workers' context; wg joins the workers.
	cancel       context.CancelFunc
	wg           sync.WaitGroup
	closeTimeout time.Duration

	mu     sync.Mutex
	subs   []*nats.Subscription
	closed bool
}

// New builds a Manager from the configured provider entries and starts
// one worker per provider. The sends run under a context derived from
// ctx that keeps its values but not its cancellation: when the server's
// context ends, Close still gives the queued and in-flight sends up to
// closeTimeout before it cancels them. m may be nil. Returns
// an empty (no-op) manager when cfgs is nil so callers don't need to gate
// every Subscribe call.
func New(ctx context.Context, log *slog.Logger, cfgs []ProviderConfig, m *metrics.Metrics) (*Manager, error) {
	httpc := &http.Client{Timeout: sendTimeout}
	providers := make([]Provider, 0, len(cfgs))
	for i, c := range cfgs {
		if c.URL == "" {
			return nil, fmt.Errorf("notify[%d]: url is required", i)
		}
		switch c.Provider {
		case "slack", "mattermost", "matrix":
			providers = append(providers, newWebhook(c, httpc))
		case "":
			return nil, fmt.Errorf("notify[%d]: provider is required (slack|mattermost|matrix)", i)
		default:
			return nil, fmt.Errorf("notify[%d]: unknown provider %q", i, c.Provider)
		}
	}
	return newManager(ctx, log, providers, queueSize, m), nil
}

// newManager starts a worker with a queue of size for each provider.
func newManager(ctx context.Context, log *slog.Logger, providers []Provider, size int, m *metrics.Metrics) *Manager {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	mgr := &Manager{log: log, cancel: cancel, closeTimeout: closeTimeout}
	for _, p := range providers {
		w := newWorker(p, size, log, m)
		mgr.workers = append(mgr.workers, w)
		mgr.wg.Go(func() { w.run(ctx) })
	}
	return mgr
}

// Enabled reports whether any providers were configured.
func (m *Manager) Enabled() bool { return len(m.workers) > 0 }

// Subscribe wires advisory subscriptions for a single cluster. Idempotent
// per call but the manager won't deduplicate; call once per cluster after
// it connects.
func (m *Manager) Subscribe(cluster *natsx.Cluster) error {
	if !m.Enabled() {
		return nil
	}
	nc := cluster.Conn()
	for _, subj := range advisorySubjects {
		sub, err := nc.Subscribe(subj, m.handlerFor(cluster, subj))
		if err != nil {
			m.log.Warn("notify subscribe failed",
				"cluster", cluster.Name(),
				"subject", subj,
				"err", err,
			)
			continue
		}
		m.mu.Lock()
		m.subs = append(m.subs, sub)
		m.mu.Unlock()
		m.log.Info("notify subscribed", "cluster", cluster.Name(), "subject", subj)
	}
	return nil
}

// Close removes every subscription, then waits up to closeTimeout for the
// workers to send what is queued and in flight; after that it cancels the
// sends that are left and waits for the workers to exit. Safe to call
// multiple times.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	for _, s := range m.subs {
		_ = s.Unsubscribe()
	}
	m.subs = nil
	for _, w := range m.workers {
		close(w.queue)
	}
	m.mu.Unlock()

	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(m.closeTimeout):
		m.log.Warn("notify: sends still running at shutdown, cancelling them", "timeout", m.closeTimeout)
		m.cancel()
		<-done
	}
	m.cancel()
}

// enqueue offers n to every provider's queue. It never blocks: NATS calls
// it on the connection's dispatch goroutine.
func (m *Manager) enqueue(n Notification) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	for _, w := range m.workers {
		w.offer(n)
	}
}

// advisorySubjects covers the broad set NATS publishes. We subscribe to
// both the account-local form (`$JS.EVENT.ADVISORY.>`) and the system-
// account bridged form (`$SYS.ACCOUNT.*.JETSTREAM.EVENT.ADVISORY.>`).
// Whichever the operator's permissions allow will land.
var advisorySubjects = []string{
	"$JS.EVENT.ADVISORY.>",
	"$SYS.ACCOUNT.*.JETSTREAM.EVENT.ADVISORY.>",
}

func (m *Manager) handlerFor(cluster *natsx.Cluster, _ string) nats.MsgHandler {
	clusterName := cluster.Name()
	return func(msg *nats.Msg) {
		ev := classify(msg.Subject, msg.Data)
		if ev == nil {
			// Subjects we subscribed to but don't yet have a formatter for
			// — drop silently to keep noise down.
			return
		}
		m.enqueue(Notification{
			Cluster: clusterName,
			Title:   ev.Title,
			Body:    ev.Body,
			Subject: msg.Subject,
		})
	}
}

// Provider is implemented by each webhook flavor.
type Provider interface {
	Name() string
	Send(ctx context.Context, n Notification) error
}

// Notification is the rendered event payload handed to providers.
type Notification struct {
	Cluster string
	Title   string
	Body    string
	Subject string
}
