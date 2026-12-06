// Package httpsrv hosts the bot's HTTP listener: a health endpoint,
// Prometheus metrics, a token-gated manifest viewer, the slash-command
// handler and the signed, single-use approval URLs.
//
// The package name avoids collision with the stdlib net/http import that
// callers also need.
package httpsrv

import (
	"context"
	"log"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/1995parham/cheshmhayash/internal/ops/approval"
	"github.com/1995parham/cheshmhayash/internal/ops/audit"
	"github.com/1995parham/cheshmhayash/internal/ops/cleanup"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/metrics"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/store"
	"github.com/1995parham/cheshmhayash/internal/ops/protect"
)

const defaultGracefulTimeout = 10 * time.Second

// Server wraps an Echo instance with the bot-specific dependencies it
// needs (manifest store, token signer, NATS connector, audit log, logger).
type Server struct {
	e          *echo.Echo
	listen     string
	store      store.Store
	log        *log.Logger
	audit      *audit.Logger
	signer     *approval.Signer
	slashToken string
	connect    cleanup.Connector
	baseURL    string
	metrics    *metrics.Metrics
	protect    *protect.Protector
}

// Options groups optional Server inputs that have grown beyond a sensible
// positional argument list. SigningKey, SlashToken and Connector are
// optional; supplying none restricts the listener to /healthz (and
// /metrics when Metrics is set). Audit may be nil; the audit logger
// already treats a nil receiver as a no-op. BaseURL is the public URL
// the bot prints into chat replies (e.g. `https://cheshmhayash.example.com`);
// only used by the on-demand scan chat command.
type Options struct {
	// SigningKey is the HMAC key of the approval and manifest-viewer
	// tokens. Empty disables /approve and /manifest.
	SigningKey string
	// ApprovalTTL is how long a signed URL stays valid; zero means
	// approval.DefaultTTL.
	ApprovalTTL time.Duration
	// SlashToken is the token the chat platform sends with each slash
	// command. Empty falls back to SigningKey (with a warning), which is
	// how deployments configured before slash_token existed keep working.
	SlashToken string
	Connector  cleanup.Connector
	Audit      *audit.Logger
	BaseURL    string
	// Metrics, when non-nil, enables the /metrics endpoint and records
	// approval-apply outcomes and latency. May be nil.
	Metrics *metrics.Metrics
	// Protect vetoes deletion of externally-managed consumers on the
	// approval path. May be nil (protects nothing).
	Protect *protect.Protector
}

// New constructs the Server. Routes are registered immediately so callers
// can list them in startup logs. SigningKey gates /manifest and /approve;
// Connector additionally gates /approve (we don't expose the deletion path
// without a way to actually delete). The slash token (SlashToken, else
// SigningKey) gates /slash.
func New(listen string, st store.Store, opts Options, logger *log.Logger) *Server {
	e := echo.New()
	s := &Server{
		e:          e,
		listen:     listen,
		store:      st,
		log:        logger,
		audit:      opts.Audit,
		signer:     approval.NewSigner(opts.SigningKey, opts.ApprovalTTL),
		slashToken: opts.SlashToken,
		connect:    opts.Connector,
		baseURL:    opts.BaseURL,
		metrics:    opts.Metrics,
		protect:    opts.Protect,
	}

	if s.slashToken == "" && opts.SigningKey != "" {
		s.slashToken = opts.SigningKey
		s.logf("WARN: bot.slash_token is not set; /slash accepts signing_key as its token, " +
			"so the chat platform holds the approval HMAC key. Set bot.slash_token to a separate secret.")
	}

	s.routes()

	return s
}

func (s *Server) routes() {
	s.e.GET("/healthz", s.health)

	// /metrics is unauthenticated, like most Prometheus targets: it holds
	// counts and durations, no manifest content. Restrict it with a
	// NetworkPolicy when that matters.
	if s.metrics != nil {
		s.e.GET("/metrics", echo.WrapHandler(s.metrics.Handler()))
	}

	if s.slashToken != "" {
		s.e.POST("/slash", s.handleSlash)
	}

	if s.signer != nil {
		s.e.GET("/manifest/:id", s.getManifest)
	}

	if s.signer != nil && s.connect != nil {
		s.e.GET("/approve/:id", s.previewApproval)
		s.e.POST("/approve/:id", s.doApproval)
	}
}

// logf logs through the server's logger, which may be nil in tests.
func (s *Server) logf(format string, args ...any) {
	if s.log != nil {
		s.log.Printf(format, args...)
	}
}

// Start launches the HTTP listener and blocks until ctx is canceled.
// StartConfig.Start handles the graceful shutdown internally.
func (s *Server) Start(ctx context.Context) error {
	sc := echo.StartConfig{
		Address:         s.listen,
		HideBanner:      true,
		HidePort:        true,
		GracefulTimeout: defaultGracefulTimeout,
	}

	return sc.Start(ctx, s.e)
}
