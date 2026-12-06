// Package serve implements `cheshmhayash serve`: the HTTP dashboard. The
// --components flag selects the parts that run in this process, so the
// same image can run the full dashboard, the API alone, or a notifier
// with no HTTP API.
package serve

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/1995parham/cheshmhayash/internal/auth"
	"github.com/1995parham/cheshmhayash/internal/cliutil"
	"github.com/1995parham/cheshmhayash/internal/codec"
	"github.com/1995parham/cheshmhayash/internal/config"
	"github.com/1995parham/cheshmhayash/internal/handler"
	"github.com/1995parham/cheshmhayash/internal/history"
	"github.com/1995parham/cheshmhayash/internal/httpserver"
	"github.com/1995parham/cheshmhayash/internal/metrics"
	"github.com/1995parham/cheshmhayash/internal/natsx"
	"github.com/1995parham/cheshmhayash/internal/notify"
	"github.com/1995parham/cheshmhayash/internal/version"
)

// Component is one part of the dashboard that --components can turn on.
type Component string

const (
	// ComponentAPI is the JSON API under /api, with the overview cache.
	ComponentAPI Component = "api"
	// ComponentUI is the built React SPA, served from --static-dir.
	ComponentUI Component = "ui"
	// ComponentNotify forwards JetStream advisories to chat webhooks.
	ComponentNotify Component = "notify"
)

// Components lists every component in the order that help text shows them.
func Components() []Component {
	return []Component{ComponentAPI, ComponentUI, ComponentNotify}
}

// ParseComponents validates names and returns the set of components they
// select. An unknown or empty name is an error, so a typo in a Helm value
// fails at start instead of silently disabling a component.
func ParseComponents(names []string) (map[Component]bool, error) {
	set := make(map[Component]bool, len(names))
	for _, raw := range names {
		// A comma-separated env var arrives as one element on some paths.
		for name := range strings.SplitSeq(raw, ",") {
			c := Component(strings.TrimSpace(name))
			if !slices.Contains(Components(), c) {
				return nil, fmt.Errorf("unknown component %q (known: %s)", name, joinComponents(Components()))
			}
			set[c] = true
		}
	}
	if len(set) == 0 {
		return nil, fmt.Errorf("no component selected (known: %s)", joinComponents(Components()))
	}
	return set, nil
}

func joinComponents(cs []Component) string {
	names := make([]string, 0, len(cs))
	for _, c := range cs {
		names = append(names, string(c))
	}
	return strings.Join(names, ", ")
}

// Command returns the `serve` command.
func Command() *cli.Command {
	return &cli.Command{
		Name:  "serve",
		Usage: "run the HTTP dashboard (API, SPA and webhook notifier)",
		Flags: []cli.Flag{
			&cli.StringSliceFlag{
				Name:    "components",
				Usage:   "components to run: " + joinComponents(Components()),
				Value:   []string{string(ComponentAPI), string(ComponentUI), string(ComponentNotify)},
				Sources: cli.EnvVars("CHESHMHAYASH_COMPONENTS"),
			},
			&cli.StringFlag{
				Name:  "static-dir",
				Usage: "directory of the built SPA (the ui component)",
				Value: "frontend/dist",
			},
			&cli.StringSliceFlag{
				Name:    "schemas",
				Usage:   "extra schemas file for the live tap; repeat for more",
				Sources: cli.EnvVars("CHESHMHAYASH_SCHEMAS"),
			},
			&cli.DurationFlag{
				Name:    "overview-period",
				Usage:   "refresh interval of the JetStream overview cache",
				Value:   natsx.DefaultOverviewPeriod,
				Sources: cli.EnvVars("CHESHMHAYASH_OVERVIEW_PERIOD"),
			},
		},
		Action: run,
	}
}

func run(ctx context.Context, cmd *cli.Command) error {
	log := slog.Default()

	components, err := ParseComponents(cmd.StringSlice("components"))
	if err != nil {
		return fmt.Errorf("--components: %w", err)
	}
	period := cmd.Duration("overview-period")
	if period <= 0 {
		return fmt.Errorf("--overview-period must be positive, got %s", period)
	}

	settings, err := cliutil.LoadSettings(cmd)
	if err != nil {
		return err
	}

	for _, c := range settings.NATS {
		log.Info("connecting", "cluster", c.Name, "url", c.URL)
	}
	mgr, err := natsx.NewManager(ctx, settings.NATS)
	if err != nil {
		return err
	}
	// Shutdown runs the defers in reverse: after httpserver.Run returns
	// (the HTTP server has drained), the overview cache's refreshers are
	// joined, then the notifier sends what it has queued, and only then
	// are the NATS connections drained.
	defer mgr.Close()

	m := metrics.New(version.String())

	if components[ComponentNotify] {
		notifier, err := startNotifier(ctx, log, mgr, settings, m)
		if err != nil {
			return err
		}
		defer notifier.Close()
	}

	opts := handler.Options{API: components[ComponentAPI], Metrics: m}
	if components[ComponentUI] {
		opts.StaticDir = cmd.String("static-dir")
	}

	var cache *natsx.OverviewCache
	var authn *auth.Authenticator
	if opts.API {
		authn, err = newAuthenticator(ctx, log, settings.Auth)
		if err != nil {
			return err
		}
		// The cache is created, the history sink is attached, and only then
		// are the refreshers started: the sink is read by the refresher
		// goroutines on every tick, so it must be set before Start.
		cache = newOverviewCache(log, mgr, period)
		cache.SetMetrics(m)
		opts.History = startHistory(log, settings.History, cache, period)
		cache.Start(ctx)
		defer cache.Stop()
		log.Info("overview cache started", "period", period)
		if opts.Tap, err = newTap(ctx, cmd, log, settings); err != nil {
			return err
		}
	}

	// The listener always runs, also for a notify-only process, so that
	// Kubernetes probes have /healthz and /readyz to call and Prometheus
	// has /metrics to scrape.
	srv := httpserver.New(settings.Server.Addr(), handler.Mux(mgr, cache, opts, log, authn))
	log.Info("starting cheshmhayash",
		"address", srv.Addr,
		"clusters", len(settings.NATS),
		"components", selected(components),
	)
	return httpserver.Run(ctx, srv, log)
}

// selected returns the enabled components in their canonical order, for
// the start-up log line.
func selected(set map[Component]bool) []Component {
	return slices.DeleteFunc(Components(), func(c Component) bool { return !set[c] })
}

// startNotifier subscribes the webhook notifier to the JetStream advisory
// subjects on every configured cluster. An empty [[notify]] list gives a
// notifier that does nothing. Close gives its queued sends a bounded time
// to finish.
func startNotifier(
	ctx context.Context,
	log *slog.Logger,
	mgr *natsx.Manager,
	settings *config.Settings,
	m *metrics.Metrics,
) (*notify.Manager, error) {
	notifier, err := notify.New(ctx, log, notifyConfigs(settings.Notify), m)
	if err != nil {
		return nil, fmt.Errorf("notify init: %w", err)
	}
	if !notifier.Enabled() {
		log.Info("notify component on, but no [[notify]] provider is configured")
		return notifier, nil
	}
	for _, c := range settings.NATS {
		cluster := mgr.Get(c.Name)
		if cluster == nil {
			continue
		}
		if err := notifier.Subscribe(cluster); err != nil {
			log.Warn("notify subscribe failed", "cluster", c.Name, "err", err)
		}
	}
	log.Info("notify enabled", "providers", len(settings.Notify))
	return notifier, nil
}

// notifyConfigs converts the typed config.Notify slice into the loose
// notify.ProviderConfig shape (decoupled to keep notify free of a config
// import cycle).
func notifyConfigs(in []config.Notify) []notify.ProviderConfig {
	out := make([]notify.ProviderConfig, 0, len(in))
	for _, n := range in {
		out = append(out, notify.ProviderConfig{
			Provider: n.Provider,
			URL:      n.URL,
			Channel:  n.Channel,
			Username: n.Username,
		})
	}
	return out
}

// newAuthenticator returns nil when auth is off, so the API behaves as it
// did before the auth feature.
func newAuthenticator(ctx context.Context, log *slog.Logger, cfg config.Auth) (*auth.Authenticator, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	authn, err := auth.New(ctx, cfg, log)
	if err != nil {
		return nil, fmt.Errorf("auth init: %w", err)
	}
	admin := cfg.Access.Admin
	log.Info("auth enabled",
		"mode", cfg.ModeOrDefault(),
		"issuer", cfg.OIDC.Issuer,
		"allowed_emails", len(cfg.Access.AllowedEmails),
		"allowed_domains", len(cfg.Access.AllowedDomains),
		"allowed_groups", len(cfg.Access.AllowedGroups),
		"admin_emails", len(admin.AllowedEmails),
		"admin_domains", len(admin.AllowedDomains),
		"admin_groups", len(admin.AllowedGroups),
		// When the admin allowlist is empty every signed-in user is an
		// admin (legacy behaviour); log it so the tier model is obvious.
		"admin_allowlist_set", !admin.IsEmpty(),
	)
	return authn, nil
}

// newTap returns the live tap configuration, or nil when [tap] is off. It
// loads the schemas the tap decodes with.
func newTap(ctx context.Context, cmd *cli.Command, log *slog.Logger, settings *config.Settings) (*handler.Tap, error) {
	t := settings.Tap
	if !t.Enabled {
		return nil, nil
	}
	schemas, err := cliutil.LoadSchemas(ctx, cmd, settings)
	if err != nil {
		return nil, fmt.Errorf("tap schemas: %w", err)
	}
	log.Info("tap enabled",
		"allow", t.Allow, "max_rate", t.MaxRate, "max_duration", t.MaxDuration(),
		"max_taps", t.MaxTaps, "role", t.Role, "custom_login", t.CustomLogin, "schema_sources", schemas.Registry.Len())
	return &handler.Tap{
		Allow:           t.Allow,
		MaxRate:         t.MaxRate,
		MaxDuration:     t.MaxDuration(),
		MaxTaps:         t.MaxTaps,
		ReadOnlyAllowed: t.Role == config.TapRoleReadOnly,
		Chains: func(force string) (codec.Chain, error) {
			if force != "" {
				if _, _, err := schemas.Registry.FindMessage(force); err != nil {
					return nil, err
				}
			}
			return schemas.Chain(force, false), nil
		},
		Schemas:     tapSchemas(schemas),
		CustomLogin: t.CustomLogin,
	}, nil
}

// tapSchemas describes the loaded schemas for the tap page.
func tapSchemas(s *cliutil.Schemas) handler.TapSchemas {
	out := handler.TapSchemas{
		TypeHeader: s.Proto("", false).HeaderName(),
		Sources:    make([]handler.TapSchemaSource, 0, len(s.Config.Sources)),
		Subjects:   make([]handler.TapSubjectRule, 0, len(s.Config.Subjects)),
	}
	for _, c := range s.Config.Sources {
		src := handler.TapSchemaSource{Name: c.Name, Type: c.Type, Path: c.Path, Repository: c.Repository}
		if loaded := s.Registry.Source(c.Name); loaded != nil {
			src.Messages = len(loaded.Messages())
			src.Skipped = len(loaded.Skipped)
		}
		out.Sources = append(out.Sources, src)
	}
	for _, r := range s.Config.Subjects {
		out.Subjects = append(out.Subjects, handler.TapSubjectRule{Match: r.Match, Message: r.Message})
	}
	return out
}

// newOverviewCache builds the background JSZ cache that
// /api/jsm/.../overview reads and /overview/stream subscribes to. It does
// not start the refreshers: call OverviewCache.Start once every sink is
// attached (see startHistory).
func newOverviewCache(log *slog.Logger, mgr *natsx.Manager, period time.Duration) *natsx.OverviewCache {
	return natsx.NewOverviewCache(mgr, log, period)
}

// startHistory wires the bounded overview history to the cache's
// refreshes. It returns nil when [history] is disabled, which makes the
// /history routes answer 503. The sink consumes the replies the cache
// already fetched — enabling the feature adds no NATS requests and no
// payload to the overview stream. It must be called before the cache is
// started.
func startHistory(log *slog.Logger, cfg config.History, cache *natsx.OverviewCache, period time.Duration) *history.Store {
	if !cfg.Enabled {
		log.Info("overview history disabled")
		return nil
	}
	store := history.New(history.Options{
		Window:              cfg.Window(),
		SamplePeriod:        period,
		MaxSamplesPerSeries: cfg.MaxSamplesPerSeries,
		MaxSeriesPerCluster: cfg.MaxSeriesPerCluster,
		MaxSeriesTotal:      cfg.MaxSeriesTotal,
	}, log)
	cache.SetSink(func(cluster string, snap natsx.OverviewSnapshot) {
		store.Record(cluster, snap.Data, snap.Updated, snap.Err)
	})
	log.Info("overview history enabled",
		"window", cfg.Window(),
		"max_samples_per_series", cfg.MaxSamplesPerSeries,
		"max_series_per_cluster", cfg.MaxSeriesPerCluster,
		"max_series_total", cfg.MaxSeriesTotal,
	)
	return store
}
