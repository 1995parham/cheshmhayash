package bot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/urfave/cli/v3"

	"github.com/1995parham/cheshmhayash/internal/ops/approval"
	"github.com/1995parham/cheshmhayash/internal/ops/audit"
	"github.com/1995parham/cheshmhayash/internal/ops/chatops"
	"github.com/1995parham/cheshmhayash/internal/ops/cleanup"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/config"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/httpsrv"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/mattermost"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/metrics"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/natsctx"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/notify"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/scheduler"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/store"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
	"github.com/1995parham/cheshmhayash/internal/ops/owners"
	"github.com/1995parham/cheshmhayash/internal/ops/protect"
	"github.com/1995parham/cheshmhayash/internal/ops/scanner"
	"github.com/1995parham/cheshmhayash/internal/version"
)

// dispatcher fans manifest notifications out to (a) the configured global
// notify sinks and (b) any owner-specific sinks that match individual
// entries. The master message — the one that carries the signed approve
// URL — always goes to the global sinks; owner sinks receive an
// informational subset of the manifest for awareness.
type dispatcher struct {
	global   []notify.Notifier
	router   *owners.Router
	perOwner map[string][]notify.Notifier
}

// botConnector is the cleanup.Connector for the running bot — same shape
// as the CLI's, but kept here so the bot package owns its NATS dialer.
func botConnector(cluster string) (*nats.Conn, func(), error) {
	nc, err := natsctx.Connect(cluster)
	if err != nil {
		return nil, nil, fmt.Errorf("connect %s: %w", cluster, err)
	}

	return nc.Conn, nc.Close, nil
}

const (
	scanTimeout     = 2 * time.Minute
	shutdownTimeout = 30 * time.Second
)

func serveCommand() *cli.Command {
	return &cli.Command{
		Name:  "serve",
		Usage: "run scheduled scans and post results to configured notify sinks",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			cfg, err := config.Load(cmd.Root().String("ops-config"))
			if err != nil {
				return err
			}

			return serve(ctx, cfg)
		},
	}
}

func serve(ctx context.Context, cfg *config.Config) error {
	if err := validateBotConfig(&cfg.Bot); err != nil {
		return err
	}

	manifestStore, err := store.Dial(cfg.Bot.Store)
	if err != nil {
		return fmt.Errorf("dial store: %w", err)
	}

	// Built once at boot so a bad glob fails the process rather than
	// silently failing to protect anything at 3am.
	guard, err := protect.New(cfg.Protect)
	if err != nil {
		return fmt.Errorf("protect: %w", err)
	}

	dispatch, err := buildDispatcher(cfg.Bot)
	if err != nil {
		return err
	}

	auditLog, err := audit.NewLogger(cfg.Bot.AuditLog)
	if err != nil {
		return fmt.Errorf("open audit log: %w", err)
	}

	defer func() { _ = auditLog.Close() }()

	logger := log.New(os.Stderr, "cheshmhayash ", log.LstdFlags|log.Lmsgprefix)

	met := metrics.New(version.String())

	sched := scheduler.New(logger)

	// nil when signing_key is empty: no signed links, /approve and
	// /manifest are off.
	signer := approval.NewSigner(cfg.Bot.SigningKey, cfg.Bot.ApprovalTTL)

	for _, s := range cfg.Bot.Schedules {
		var job scheduler.Job

		switch s.Kind {
		case config.KindStreamUnlimited:
			job = buildStreamCheckJob(s, dispatch, auditLog, met, logger)
		case config.KindPeerCheck:
			job = buildPeerCheckJob(s, dispatch, auditLog, met, logger)
		case config.KindStreamReport:
			job = buildStreamReportJob(s, dispatch, auditLog, met, logger)
		default: // "" or consumer-stale
			job = buildScanJob(s, manifestStore, dispatch, cfg.Bot.HTTP.BaseURL, signer, auditLog, met, guard, logger)
		}

		if err := sched.Add(job); err != nil { //nolint:contextcheck // job carries its own ctx via Job.Run
			return fmt.Errorf("add schedule %s: %w", s.Name, err)
		}
	}

	sched.Start()
	logger.Printf("bot started: schedules=%d notify=%d owners=%d store=%s",
		len(cfg.Bot.Schedules), len(dispatch.global), len(dispatch.perOwner), manifestStore.Name())

	httpErrCh := make(chan error, 1)

	// Deps the chat command dispatcher needs. Both transports use the
	// same set — HTTP slash and the Mattermost WebSocket listener both
	// route through chatops.Dispatch.
	deps := chatops.Deps{
		Store:   manifestStore,
		Audit:   auditLog,
		BaseURL: cfg.Bot.HTTP.BaseURL,
		Signer:  signer,
	}

	if cfg.Bot.HTTP.Listen != "" {
		server := httpsrv.New(cfg.Bot.HTTP.Listen, manifestStore,
			httpsrv.Options{
				SigningKey:  cfg.Bot.SigningKey,
				ApprovalTTL: cfg.Bot.ApprovalTTL,
				SlashToken:  cfg.Bot.SlashToken,
				Connector:   botConnector,
				Audit:       auditLog,
				BaseURL:     cfg.Bot.HTTP.BaseURL,
				Metrics:     met,
				Protect:     guard,
			},
			logger,
		)

		go func() {
			logger.Printf("http listener: %s", cfg.Bot.HTTP.Listen)

			httpErrCh <- server.Start(ctx)
		}()
	} else {
		logger.Print("http listener: disabled (no bot.http.listen configured)")
	}

	if cfg.Bot.Mattermost.Enabled {
		// A misconfigured block (missing token, empty server) is still
		// fatal — there's no point pretending to listen when the
		// config is unusable. But a *Mattermost-side* failure (REST
		// unreachable, team not yet joined) is recoverable: the
		// listener logs and retries forever in its own goroutine, and
		// the scheduler + HTTP listener keep running without it.
		if err := startMattermostListener(ctx, cfg.Bot.Mattermost, deps, logger); err != nil {
			return fmt.Errorf("mattermost listener: %w", err)
		}
	}

	select {
	case <-ctx.Done():
	case err := <-httpErrCh:
		if err != nil {
			logger.Printf("http server stopped early: %v", err)
		}
	}

	logger.Print("shutting down...")

	// Use a fresh ctx for shutdown — the parent has already been canceled
	// (that's how we got here) and we still want shutdownTimeout to apply.
	stopCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	sched.Stop(stopCtx) //nolint:contextcheck // shutdown deliberately uses a fresh deadline, see comment above
	logger.Print("stopped")

	return nil
}

// startMattermostListener resolves the bot token (file > inline),
// constructs the Listener, and launches its Run goroutine. Only
// configuration errors (missing/unreadable token, missing required
// field) are fatal — Listener.Run handles transient Mattermost
// failures itself with retry + backoff, so a Mattermost outage at
// pod start no longer crashes the scheduler.
func startMattermostListener(ctx context.Context, cfg config.Mattermost, deps chatops.Deps, logger *log.Logger) error {
	token := cfg.Token
	if cfg.TokenFile != "" {
		raw, err := os.ReadFile(cfg.TokenFile)
		if err != nil {
			return fmt.Errorf("read token_file: %w", err)
		}

		token = strings.TrimSpace(string(raw))
	}

	listener, err := mattermost.New(mattermost.Config{
		Server:  cfg.Server,
		Token:   token,
		Team:    cfg.Team,
		Channel: cfg.Channel,
		Trigger: cfg.Trigger,
	}, deps, logger)
	if err != nil {
		return err
	}

	go func() {
		_ = listener.Run(ctx)
	}()

	return nil
}

func validateBotConfig(b *config.Bot) error {
	if len(b.Schedules) == 0 {
		return errors.New("bot.schedules is empty — define at least one schedule")
	}

	if b.Store == "" {
		return errors.New("bot.store is required (e.g. file:///var/lib/cheshmhayash/manifests)")
	}

	if len(b.Notify) == 0 {
		return errors.New("bot.notify is empty — add at least one URL (use stdout:// for testing)")
	}

	for i, s := range b.Schedules {
		if s.Name == "" || s.Cron == "" || s.Context == "" {
			return fmt.Errorf("bot.schedules[%d]: name, cron, and context are required", i)
		}

		switch s.Kind {
		case "", config.KindConsumerStale, config.KindStreamUnlimited, config.KindPeerCheck, config.KindStreamReport:
		default:
			return fmt.Errorf("bot.schedules[%d]: unknown kind %q", i, s.Kind)
		}

		// Reject rather than ignore: the other kinds are notify-only reports,
		// and someone setting auto_delete on a peer-check clearly expects
		// cheshmhayash to act on it. Failing loudly at boot beats a flag that
		// silently does nothing.
		if s.AutoDelete && s.Kind != "" && s.Kind != config.KindConsumerStale {
			return fmt.Errorf("bot.schedules[%d]: auto_delete is only valid for kind %q, not %q",
				i, config.KindConsumerStale, s.Kind)
		}
	}

	return nil
}

func dialNotifiers(urls []string) ([]notify.Notifier, error) {
	out := make([]notify.Notifier, 0, len(urls))
	for _, u := range urls {
		n, err := notify.Dial(u)
		if err != nil {
			return nil, fmt.Errorf("notify url %q: %w", u, err)
		}

		out = append(out, n)
	}

	return out, nil
}

// buildDispatcher wires the global notify list, the owner router, and a
// per-owner notifier map. Owner notify lists are validated and dialed up
// front so a typo crashes serve at startup, not at the first scan.
func buildDispatcher(b config.Bot) (*dispatcher, error) {
	global, err := dialNotifiers(b.Notify)
	if err != nil {
		return nil, err
	}

	router, err := owners.NewRouter(b.Owners)
	if err != nil {
		return nil, fmt.Errorf("owners: %w", err)
	}

	perOwner := map[string][]notify.Notifier{}

	for _, o := range b.Owners {
		ns, err := dialNotifiers(o.Notify)
		if err != nil {
			return nil, fmt.Errorf("owner %q notify: %w", o.Name, err)
		}

		perOwner[o.Name] = ns
	}

	return &dispatcher{global: global, router: router, perOwner: perOwner}, nil
}

// buildScanJob captures one schedule's settings and returns the function
// the scheduler will fire on the cron clock.
func buildScanJob(s config.Schedule, manifestStore store.Store, dispatch *dispatcher, baseURL string, signer *approval.Signer, auditLog *audit.Logger, met *metrics.Metrics, guard *protect.Protector, logger *log.Logger) scheduler.Job {
	return scheduler.Job{
		Name: s.Name,
		Spec: s.Cron,
		Run: func(ctx context.Context) error {
			start := time.Now()
			candidates, err := runScan(ctx, s, manifestStore, dispatch, baseURL, signer, auditLog, guard, logger)
			met.ObserveScan(s.Name, config.KindConsumerStale, candidates, time.Since(start), err)

			return err
		},
	}
}

// buildStreamCheckJob captures a stream-unlimited schedule and returns the
// function the scheduler fires. Unlike a scan job it produces no manifest and
// no approve URL — it is a notify-only report (cheshmhayash never deletes a stream).
func buildStreamCheckJob(s config.Schedule, dispatch *dispatcher, auditLog *audit.Logger, met *metrics.Metrics, logger *log.Logger) scheduler.Job {
	return scheduler.Job{
		Name: s.Name,
		Spec: s.Cron,
		Run: func(ctx context.Context) error {
			start := time.Now()
			candidates, err := runStreamCheck(ctx, s, dispatch, auditLog, logger)
			met.ObserveScan(s.Name, config.KindStreamUnlimited, candidates, time.Since(start), err)

			return err
		},
	}
}

func runStreamCheck(ctx context.Context, s config.Schedule, dispatch *dispatcher, auditLog *audit.Logger, logger *log.Logger) (int, error) {
	scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()

	nc, err := natsctx.Connect(s.Context)
	if err != nil {
		return 0, fmt.Errorf("connect %s: %w", s.Context, err)
	}
	defer nc.Close()

	rows, err := scanner.ScanUnlimitedStreams(scanCtx, nc)
	if err != nil {
		return 0, fmt.Errorf("stream check: %w", err)
	}

	logger.Printf("schedule=%s unlimited-streams=%d", s.Name, len(rows))

	_ = auditLog.Log(audit.Event{Kind: "stream-check", Schedule: s.Name, Entries: len(rows)})

	if len(rows) == 0 {
		// Nothing unbounded; stay quiet rather than posting an all-clear.
		return 0, nil
	}

	msg := buildStreamCheckMessage(s, rows)
	for _, n := range dispatch.global {
		if err := n.Post(ctx, msg); err != nil {
			logger.Printf("notify global sink=%s: %v", n.Name(), err)
		}
	}

	return len(rows), nil
}

// buildPeerCheckJob captures a peer-check schedule. Notify-only: it reports
// ghost peers but never evicts one (peer-remove is a deliberate human action).
func buildPeerCheckJob(s config.Schedule, dispatch *dispatcher, auditLog *audit.Logger, met *metrics.Metrics, logger *log.Logger) scheduler.Job {
	return scheduler.Job{
		Name: s.Name,
		Spec: s.Cron,
		Run: func(ctx context.Context) error {
			start := time.Now()
			candidates, err := runPeerCheck(ctx, s, dispatch, auditLog, logger)
			met.ObserveScan(s.Name, config.KindPeerCheck, candidates, time.Since(start), err)

			return err
		},
	}
}

func runPeerCheck(ctx context.Context, s config.Schedule, dispatch *dispatcher, auditLog *audit.Logger, logger *log.Logger) (int, error) {
	scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()

	nc, err := natsctx.Connect(s.Context)
	if err != nil {
		return 0, fmt.Errorf("connect %s: %w", s.Context, err)
	}
	defer nc.Close()

	rows, err := scanner.CheckPeers(scanCtx, nc)
	if err != nil {
		return 0, fmt.Errorf("peer check: %w", err)
	}

	ghosts := scanner.GhostPeers(rows)

	logger.Printf("schedule=%s ghost-peers=%d", s.Name, len(ghosts))

	_ = auditLog.Log(audit.Event{Kind: "peer-check", Schedule: s.Name, Entries: len(ghosts)})

	if len(ghosts) == 0 {
		// No ghosts; stay quiet rather than posting an all-clear.
		return 0, nil
	}

	msg := buildPeerCheckMessage(s, ghosts)
	for _, n := range dispatch.global {
		if err := n.Post(ctx, msg); err != nil {
			logger.Printf("notify global sink=%s: %v", n.Name(), err)
		}
	}

	return len(ghosts), nil
}

// buildStreamReportJob captures a stream-report schedule. Notify-only: it flags
// under-replicated streams (raising replication is a human stream edit).
func buildStreamReportJob(s config.Schedule, dispatch *dispatcher, auditLog *audit.Logger, met *metrics.Metrics, logger *log.Logger) scheduler.Job {
	return scheduler.Job{
		Name: s.Name,
		Spec: s.Cron,
		Run: func(ctx context.Context) error {
			start := time.Now()
			candidates, err := runStreamReport(ctx, s, dispatch, auditLog, logger)
			met.ObserveScan(s.Name, config.KindStreamReport, candidates, time.Since(start), err)

			return err
		},
	}
}

func runStreamReport(ctx context.Context, s config.Schedule, dispatch *dispatcher, auditLog *audit.Logger, logger *log.Logger) (int, error) {
	scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()

	nc, err := natsctx.Connect(s.Context)
	if err != nil {
		return 0, fmt.Errorf("connect %s: %w", s.Context, err)
	}
	defer nc.Close()

	rows, err := scanner.ReportStreams(scanCtx, nc, s.Stream)
	if err != nil {
		return 0, fmt.Errorf("stream report: %w", err)
	}

	under := scanner.UnderReplicated(rows)

	logger.Printf("schedule=%s under-replicated-streams=%d", s.Name, len(under))

	_ = auditLog.Log(audit.Event{Kind: "stream-report", Schedule: s.Name, Entries: len(under)})

	if len(under) == 0 {
		// Every stream has redundancy; stay quiet.
		return 0, nil
	}

	msg := buildStreamReportMessage(s, under, scanner.PlacementSkew(rows))
	for _, n := range dispatch.global {
		if err := n.Post(ctx, msg); err != nil {
			logger.Printf("notify global sink=%s: %v", n.Name(), err)
		}
	}

	return len(under), nil
}

func runScan(ctx context.Context, s config.Schedule, manifestStore store.Store, dispatch *dispatcher, baseURL string, signer *approval.Signer, auditLog *audit.Logger, guard *protect.Protector, logger *log.Logger) (int, error) {
	scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()

	nc, err := natsctx.Connect(s.Context)
	if err != nil {
		return 0, fmt.Errorf("connect %s: %w", s.Context, err)
	}
	defer nc.Close()

	var peer *natsctx.Conn
	if s.PeerContext != "" {
		peer, err = natsctx.Connect(s.PeerContext)
		if err != nil {
			return 0, fmt.Errorf("connect peer %s: %w", s.PeerContext, err)
		}
		defer peer.Close()
	}

	opts := scanner.Options{
		Stream:     s.Stream,
		MinPending: s.MinPending,
		MinIdle:    s.MinIdle,
		Protect:    guard,
	}

	rows, err := scanner.Scan(scanCtx, nc, peer, opts)
	if err != nil {
		return 0, fmt.Errorf("scan: %w", err)
	}

	m := buildManifest(s, rows)
	logger.Printf("schedule=%s entries=%d", s.Name, len(m.Entries))

	if len(m.Entries) == 0 {
		_ = auditLog.Log(audit.Event{Kind: "scan", Schedule: s.Name, Entries: 0})
		// Nothing to do; don't generate noise. Future: optional "all clear" ping.
		return 0, nil
	}

	if s.AutoDelete {
		return autoDelete(ctx, s, m, dispatch, auditLog, guard, logger)
	}

	id := fmt.Sprintf("%s-%s", s.Name, time.Now().UTC().Format("20060102T150405Z"))
	if err := manifestStore.Put(ctx, id, m); err != nil {
		return 0, fmt.Errorf("store manifest %s: %w", id, err)
	}

	_ = auditLog.Log(audit.Event{Kind: "scan", Schedule: s.Name, Manifest: id, Entries: len(m.Entries)})

	// Signed links need both a public URL and a signing key. Without them
	// the message goes out with no links; `show <id>` in chat still works.
	var links approval.Links

	if baseURL != "" && signer != nil {
		links, err = signer.Links(ctx, manifestStore, baseURL, id)
		if err != nil {
			logger.Printf("schedule %s: sign links for %s: %v", s.Name, id, err)
		}
	}

	dispatch.post(ctx, s, m, id, links, logger)

	return len(m.Entries), nil
}

// autoDelete is the unattended deletion path: instead of storing the
// manifest and announcing an approval link, apply it immediately.
//
// The approval gate is what this schedule gives up — deliberately, since the
// operator asked for it. Everything else Apply does still runs: each consumer
// is re-verified against live state microseconds before deletion, and any
// consumer owned by an external controller is refused outright. The manifest
// is still built (it is the input to Apply) and the outcome still lands in
// the audit log, so an auto-delete run is as reconstructible after the fact
// as an approved one.
func autoDelete(ctx context.Context, s config.Schedule, m *manifest.Manifest, dispatch *dispatcher, auditLog *audit.Logger, guard *protect.Protector, logger *log.Logger) (int, error) {
	skipActivePeers(m)

	result, err := cleanup.Apply(ctx, m, cleanup.Options{
		Connect: botConnector,
		Protect: guard,
	})

	logger.Printf("schedule=%s auto-delete: %s", s.Name, result.Summary())

	_ = auditLog.Log(audit.Event{
		Kind: "auto-delete", Schedule: s.Name, Entries: len(m.Entries),
		Result: result.Summary(),
		Error:  errText(err),
	})

	// Deletion that nobody is asked to approve still has to be visible, so
	// the run is announced after the fact rather than before.
	if result.Deleted > 0 || result.Failed > 0 {
		msg := buildAutoDeleteMessage(s, result)
		for _, n := range dispatch.global {
			if postErr := n.Post(ctx, msg); postErr != nil {
				logger.Printf("notify global sink=%s: %v", n.Name(), postErr)
			}
		}
	}

	return result.Deleted, err
}

// skipActivePeers keeps a consumer that is stale here but active on the
// schedule's peer cluster out of an unattended run. Its client has usually
// failed over to the peer and will come back; a deleted durable is then
// re-created with the client's own deliver policy, which can replay the whole
// stream. A human may still delete it through an approved manifest.
func skipActivePeers(m *manifest.Manifest) {
	for i := range m.Entries {
		if m.Entries[i].PeerStatus == string(scanner.StatusActive) {
			m.Entries[i].Skip = true
			m.Entries[i].Reason = "active on the peer cluster"
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}

// buildAutoDeleteMessage reports what an auto-delete schedule actually did.
// Unlike buildMessage it carries no approve URL — there is nothing left to
// approve.
func buildAutoDeleteMessage(s config.Schedule, r *cleanup.Result) notify.Message {
	var body strings.Builder

	fmt.Fprintf(&body, "Schedule **%s** auto-deleted %d stale consumer", s.Name, r.Deleted)

	if r.Deleted != 1 {
		body.WriteString("s")
	}

	body.WriteString(".\n")
	fmt.Fprintf(&body, "\n%s\n\n", r.Summary())

	shown := 0

	for _, ev := range r.Events {
		if ev.Action != cleanup.ActionDeleted && ev.Action != cleanup.ActionFailed {
			continue
		}

		if shown >= 10 {
			fmt.Fprintf(&body, "...and more, see the audit log\n")

			break
		}

		fmt.Fprintf(&body, "- `%s/%s` %s %s\n", ev.Stream, ev.Consumer, ev.Action, ev.Detail)

		shown++
	}

	return notify.Message{
		Title: fmt.Sprintf("cheshmhayash auto-delete (%s)", s.Name),
		Body:  body.String(),
	}
}

// post fans the manifest out: per-owner subset messages to each owner's
// notify list (no approve URL — owners get visibility, not approval),
// and the full manifest with the signed approve URL to the global list.
func (d *dispatcher) post(ctx context.Context, s config.Schedule, m *manifest.Manifest, id string, links approval.Links, logger *log.Logger) {
	if len(d.perOwner) > 0 {
		grouped := d.router.Group(m.Entries)
		for ownerName, entries := range grouped {
			sinks := d.perOwner[ownerName]
			if len(sinks) == 0 || len(entries) == 0 {
				continue
			}

			msg := buildOwnerMessage(s, ownerName, entries)
			for _, n := range sinks {
				if err := n.Post(ctx, msg); err != nil {
					logger.Printf("notify owner=%s sink=%s: %v", ownerName, n.Name(), err)
				}
			}
		}
	}

	master := buildMessage(s, m, id, links)
	for _, n := range d.global {
		if err := n.Post(ctx, master); err != nil {
			logger.Printf("notify global sink=%s: %v", n.Name(), err)
		}
	}
}

func buildManifest(s config.Schedule, rows []scanner.Row) *manifest.Manifest {
	m := &manifest.Manifest{
		Version:     manifest.Version,
		GeneratedAt: time.Now().UTC(),
		GeneratedBy: "cheshmhayash " + version.String(),
		Scan: manifest.ScanInfo{
			Context:     s.Context,
			PeerContext: s.PeerContext,
			Stream:      s.Stream,
			MinPending:  s.MinPending,
			MinIdle:     s.MinIdle,
		},
	}

	for _, r := range rows {
		if r.Status != scanner.StatusStale {
			continue
		}

		m.Entries = append(m.Entries, manifest.Entry{
			Cluster:    r.Cluster,
			Stream:     r.Stream,
			Consumer:   r.Consumer,
			Status:     string(r.Status),
			PeerStatus: string(r.PeerStatus),
			NumPending: r.NumPending,
			Idle:       r.Idle.Truncate(time.Second),
			LastAck:    r.LastAck.UTC(),
		})
	}

	return m
}

// buildMessage renders the global message for a stored manifest. links are
// the signed approve and viewer URLs; they are empty when the bot has no
// base_url or signing_key, and the message then carries no links.
func buildMessage(s config.Schedule, m *manifest.Manifest, id string, links approval.Links) notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Schedule **%s** found %d stale consumer", s.Name, len(m.Entries))

	if len(m.Entries) != 1 {
		body.WriteString("s")
	}

	body.WriteString(":\n")

	for i, e := range m.Entries {
		if i >= 10 {
			fmt.Fprintf(&body, "...and %d more\n", len(m.Entries)-10)

			break
		}

		fmt.Fprintf(&body, "- `%s/%s` (pending=%d, idle=%s)\n", e.Stream, e.Consumer, e.NumPending, e.Idle)
	}

	if links.Approve != "" {
		fmt.Fprintf(&body, "\nApprove (works once, until the link expires): %s\n", links.Approve)
	}

	return notify.Message{
		Title:      fmt.Sprintf("cheshmhayash cleanup candidates (%s)", s.Name),
		Body:       body.String(),
		ManifestID: id,
		Link:       links.View,
	}
}

// buildStreamCheckMessage renders the unlimited-streams report. No approve
// URL or manifest link: the fix (setting a retention limit) is a human config
// change, not a cheshmhayash deletion.
func buildStreamCheckMessage(s config.Schedule, rows []scanner.StreamRow) notify.Message {
	const maxList = 20

	var body strings.Builder
	fmt.Fprintf(&body, "Schedule **%s** found %d stream", s.Name, len(rows))

	if len(rows) != 1 {
		body.WriteString("s")
	}

	fmt.Fprintf(&body, " with no retention limit on `%s`:\n", s.Context)

	for i, r := range rows {
		if i >= maxList {
			fmt.Fprintf(&body, "...and %d more\n", len(rows)-maxList)

			break
		}

		fmt.Fprintf(&body, "- `%s` (R=%d, msgs=%d, %.1f MiB)\n",
			r.Stream, r.Replicas, r.Messages, float64(r.Bytes)/(1<<20))
	}

	body.WriteString("\n_No MaxAge/MaxBytes/MaxMsgs — these grow until disk or memory pressure. Set a limit if unbounded growth isn't intended._")

	return notify.Message{
		Title: fmt.Sprintf("cheshmhayash unlimited streams (%s)", s.Name),
		Body:  body.String(),
	}
}

// buildPeerCheckMessage renders the ghost-peer report. No approve URL: the fix
// (peer-remove) is a deliberate operator action, not a cheshmhayash deletion.
func buildPeerCheckMessage(s config.Schedule, ghosts []scanner.PeerRow) notify.Message {
	const maxList = 20

	var body strings.Builder
	fmt.Fprintf(&body, "Schedule **%s** found %d ghost peer", s.Name, len(ghosts))

	if len(ghosts) != 1 {
		body.WriteString("s")
	}

	fmt.Fprintf(&body, " on `%s`:\n", s.Context)

	for i, g := range ghosts {
		if i >= maxList {
			fmt.Fprintf(&body, "...and %d more\n", len(ghosts)-maxList)

			break
		}

		fmt.Fprintf(&body, "- `%s` (offline in %d/%d Raft groups, e.g. %s)\n",
			g.Peer, g.Offline, g.Groups, strings.Join(g.Sample, ", "))
	}

	body.WriteString("\n_Offline in every Raft group that lists them and leading none — likely a server removed without `peer-remove` and still pinned into replica sets._")

	return notify.Message{
		Title: fmt.Sprintf("cheshmhayash ghost peers (%s)", s.Name),
		Body:  body.String(),
	}
}

// buildStreamReportMessage renders the under-replicated stream report with a
// short placement-skew summary. No approve URL: raising replication is a human
// stream edit, not a cheshmhayash deletion.
func buildStreamReportMessage(s config.Schedule, under []scanner.StreamReportRow, skew []scanner.ServerLoad) notify.Message {
	const (
		maxList = 20
		maxSkew = 5
	)

	var body strings.Builder
	fmt.Fprintf(&body, "Schedule **%s** found %d under-replicated stream", s.Name, len(under))

	if len(under) != 1 {
		body.WriteString("s")
	}

	fmt.Fprintf(&body, " on `%s`:\n", s.Context)

	for i, r := range under {
		if i >= maxList {
			fmt.Fprintf(&body, "...and %d more\n", len(under)-maxList)

			break
		}

		fmt.Fprintf(&body, "- `%s` (R=%d, msgs=%d)\n", r.Stream, r.Replicas, r.Messages)
	}

	if len(skew) > 0 {
		body.WriteString("\nPlacement skew (top servers):\n")

		for i, sv := range skew {
			if i >= maxSkew {
				break
			}

			fmt.Fprintf(&body, "- `%s` leads %d, hosts %d\n", sv.Server, sv.Leads, sv.Replicas)
		}
	}

	body.WriteString("\n_R<2 means no redundancy — a single node loss takes the stream offline. Raise replicas with a stream edit._")

	return notify.Message{
		Title: fmt.Sprintf("cheshmhayash under-replicated streams (%s)", s.Name),
		Body:  body.String(),
	}
}

// buildOwnerMessage renders the owner-scoped subset of a manifest. No
// approve URL: owners get visibility so they can flag entries that
// shouldn't be deleted; the operator with the global notification holds
// the actual approval URL.
func buildOwnerMessage(s config.Schedule, ownerName string, entries []manifest.Entry) notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Schedule **%s** flagged %d consumer", s.Name, len(entries))

	if len(entries) != 1 {
		body.WriteString("s")
	}

	fmt.Fprintf(&body, " owned by **%s**:\n", ownerName)

	for i, e := range entries {
		if i >= 10 {
			fmt.Fprintf(&body, "...and %d more\n", len(entries)-10)

			break
		}

		fmt.Fprintf(&body, "- `%s/%s` (pending=%d, idle=%s)\n", e.Stream, e.Consumer, e.NumPending, e.Idle)
	}

	body.WriteString("\n_Approval happens centrally — flag any of these to your operator if they should be preserved._")

	return notify.Message{
		Title: fmt.Sprintf("cheshmhayash cleanup candidates for %s (%s)", ownerName, s.Name),
		Body:  body.String(),
	}
}
