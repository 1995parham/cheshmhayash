// Package handler exposes cheshmhayash's HTTP API. Routes are registered on
// the stdlib http.ServeMux (Go 1.22+ pattern syntax with method+path).
package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/auth"
	"github.com/1995parham/cheshmhayash/internal/history"
	"github.com/1995parham/cheshmhayash/internal/metrics"
	"github.com/1995parham/cheshmhayash/internal/natsx"
	"github.com/1995parham/cheshmhayash/internal/version"
)

// Options selects which parts of the dashboard the Mux serves. The serve
// command builds it from its --components flag, so one image can run the
// API, the SPA, or both.
type Options struct {
	// API registers /api/admin, /api/jsm, /api/version and /api/auth.
	API bool
	// StaticDir, when non-empty, serves the built SPA from that directory
	// with an index.html fallback at /.
	StaticDir string
	// Tap, when non-nil and API is on, registers the live tap under
	// /api/tap.
	Tap *Tap
	// History, when non-nil and API is on, serves the bounded overview
	// history under /api/jsm/clusters/{c}/history. When nil those routes
	// answer 503 ("disabled") instead of falling through to the SPA.
	History *history.Store
	// Metrics, when non-nil, is served at /metrics and records the SSE
	// streams and taps. When nil, /metrics answers 404.
	Metrics *metrics.Metrics
}

// Mux returns a ServeMux with /healthz, /readyz, /metrics and the parts
// that opts selects: the /api routes and the static-file SPA fallback at
// /. The HTTP MCP transport is served by `cheshmhayash mcp --http`; see MCPMux.
//
// cache is optional; when nil, /api/jsm/.../overview falls back to a
// live NATS call on every request and /overview/stream returns 503.
//
// authn is optional. When non-nil and Enabled, /api/auth/* endpoints are
// registered and all /api/* routes are wrapped in the session-check
// middleware.
func Mux(
	mgr *natsx.Manager,
	cache *natsx.OverviewCache,
	opts Options,
	logger *slog.Logger,
	authn *auth.Authenticator,
) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	// /readyz and /metrics, like /healthz, are outside /api/ and so public
	// when auth is on (auth.isPublic): probes and scrapers carry no session.
	mux.HandleFunc("GET /readyz", readyz(mgr, cache))
	mux.Handle("GET /metrics", opts.Metrics.Handler())

	if opts.API {
		admin := admin{mgr: mgr, log: logger}
		admin.register(mux)

		jsm := jsm{mgr: mgr, cache: cache, hist: opts.History, metrics: opts.Metrics, log: logger}
		jsm.register(mux)

		// /api/version is intentionally public (see auth.isPublic) so the SPA
		// footer and the login screen can render the build tag pre-auth.
		mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, map[string]string{"version": version.String()})
		})

		if opts.Tap != nil {
			tap := &tapHandler{mgr: mgr, cfg: opts.Tap, metrics: opts.Metrics, log: logger}
			tap.register(mux)
		}

		if authn.Enabled() {
			authn.Register(mux)
		}
	} else {
		// Without the API, /api/* must not fall through to the SPA's
		// index.html fallback and answer 200 with HTML.
		mux.Handle("/api/", http.NotFoundHandler())
	}

	if opts.StaticDir != "" {
		spa(mux, opts.StaticDir)
	}

	var inner http.Handler = mux
	if authn.Enabled() {
		inner = authn.Middleware(mux)
	}
	// The SPA is served from the same origin as the API (the Vite dev
	// server proxies /api), so the dashboard sends no CORS headers and
	// refuses cross-origin unsafe requests: a session cookie must not let
	// another site's page purge a stream. Requests without Origin and
	// Sec-Fetch-Site (curl, scripts) are not browsers and pass.
	return securityHeaders(requestLog(logger, http.NewCrossOriginProtection().Handler(inner)))
}

// MCPMux builds the HTTP handler for the MCP server
// (`cheshmhayash mcp --http`): a liveness probe at /healthz, the MCP
// Streamable HTTP transport at /mcp, and the RFC 9728 OAuth metadata
// endpoints. It shares the dashboard's request log. mcpCORS answers the
// browser preflight; the MCP handler itself refuses browser Origins that
// are not on its --allowed-origin list (see internal/mcp).
//
// authn is optional (nil ⇒ no auth). mcpKeys, when non-empty, gates /mcp
// with bearer-token auth independently of authn — MCP keys work even with
// OIDC disabled. The well-known metadata is registered only when
// auth.mcp_oauth is enabled.
func MCPMux(
	mcpHandler http.Handler,
	authn *auth.Authenticator,
	mcpKeys []auth.KeyMatcher,
	logger *slog.Logger,
) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	mux.Handle("/mcp", authn.MCPMiddleware(mcpKeys, mcpHandler))
	// Advertise OAuth 2.0 Protected Resource Metadata (RFC 9728) so MCP
	// clients can discover the OIDC authorization server. No-op unless
	// auth.mcp_oauth is enabled.
	authn.RegisterMCPMetadata(mux)

	return mcpCORS(requestLog(logger, mux))
}

// Cache rules of the SPA. Vite names every file under /assets/ by its
// content hash, so a browser may keep one forever. index.html keeps its
// name across releases and points at the new hashes, so a browser must
// check it on every load; without a header it guesses a lifetime from
// Last-Modified and keeps loading the old bundle after a release.
const (
	cacheIndex  = "no-cache"
	cacheAssets = "public, max-age=31536000, immutable"
)

// spa serves the built SPA from staticDir. Unknown paths fall back to
// index.html so client-side routes resolve.
func spa(mux *http.ServeMux, dir string) {
	fs := http.FileServer(http.Dir(dir))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// If the requested file exists on disk, serve it. Otherwise fall
		// back to index.html.
		if r.URL.Path != "/" {
			f, err := http.Dir(dir).Open(strings.TrimPrefix(r.URL.Path, "/"))
			if err == nil {
				_ = f.Close()
				if strings.HasPrefix(r.URL.Path, "/assets/") {
					w.Header().Set("Cache-Control", cacheAssets)
				}
				fs.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("Cache-Control", cacheIndex)
		http.ServeFile(w, r, dir+"/index.html")
	})
}

// ----- errors / encoding helpers ---------------------------------------

type apiError struct {
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Default().Error("encode response", "err", err)
	}
}

// writeRaw streams an already-JSON payload back to the client without a
// second encode pass. Used for everything that comes straight from NATS.
// Success-only (200) — error paths go through writeJSON/upstreamError.
func writeRaw(w http.ResponseWriter, body json.RawMessage) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func writeRawArray(w http.ResponseWriter, items []json.RawMessage) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if len(items) == 0 {
		_, _ = w.Write([]byte("[]"))
		return
	}
	_, _ = w.Write([]byte("["))
	for i, b := range items {
		if i > 0 {
			_, _ = w.Write([]byte(","))
		}
		_, _ = w.Write(b)
	}
	_, _ = w.Write([]byte("]"))
}

// upstreamError translates an error of a natsx call to a status with a
// JSON body so the frontend can show it: a name that cannot be a subject
// token is the caller's 400, no responders is a 503 (nothing serves the
// subject: JetStream is off, the login is not in the system account, or
// the server is gone), a timeout is a 504, and anything else a 502.
func upstreamError(w http.ResponseWriter, log *slog.Logger, err error) {
	if errors.Is(err, natsx.ErrInvalidToken) {
		writeJSON(w, http.StatusBadRequest, apiError{Message: err.Error()})
		return
	}
	log.Warn("upstream request failed", "err", err)
	status, msg := http.StatusBadGateway, err.Error()
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		status = http.StatusServiceUnavailable
		msg = "no NATS server answered; check that JetStream is enabled and the login is in the system account: " + msg
	case errors.Is(err, nats.ErrTimeout):
		status = http.StatusGatewayTimeout
	}
	writeJSON(w, status, apiError{Message: msg})
}

// ----- middleware ------------------------------------------------------

// contentSecurityPolicy fits the built SPA: Vite emits module scripts and
// no inline script, CodeMirror and React style attributes need inline
// styles, images are /banner.png and data: URIs (favicon, CSS icons), and
// every fetch, EventSource and tap stream goes to the same origin.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; " +
	"style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; " +
	"connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; " +
	"frame-ancestors 'none'"

// securityHeaders sets the browser hardening headers on every dashboard
// response.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// mcpCORS lets the browser preflight of an MCP client on another origin (an
// inspector) through to `mcp --http`; the MCP handler then decides by its
// --allowed-origin list. It is safe there and only there: /mcp authenticates
// with an Authorization bearer token, never a cookie, so a foreign page
// gains nothing it could not do itself. The dashboard must not use it.
func mcpCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		// The wildcard does not cover Authorization, so it is named.
		w.Header().Set("Access-Control-Allow-Headers", "*, Authorization")
		w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id, WWW-Authenticate")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// quietPaths are probe and scrape paths that requestLog logs at Debug.
var quietPaths = map[string]bool{"/healthz": true, "/readyz": true, "/metrics": true}

// requestLog emits one slog line per request. Probe and scrape hits
// (quietPaths) go out at Debug rather than Info: at the chart's 5s probe
// period they add up to tens of thousands of lines a day, and container
// logs count against a pod's ephemeral-storage limit, which is enough to
// get a pod evicted within a few weeks on a tight LimitRange.
// LOG_LEVEL=debug brings them back.
func requestLog(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		level := slog.LevelInfo
		if quietPaths[r.URL.Path] {
			level = slog.LevelDebug
		}
		log.Log(r.Context(), level, "http",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rw.status,
			"remote", r.RemoteAddr,
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter

	status int
}

func (r *statusRecorder) WriteHeader(c int) { r.status = c; r.ResponseWriter.WriteHeader(c) }

// Unwrap lets http.ResponseController reach the underlying writer's
// Flush, SetWriteDeadline and other optional methods.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Flush passes through to the underlying writer for handlers that still
// assert http.Flusher (the /mcp GET stream); the dashboard's SSE handlers
// use http.ResponseController, which goes through Unwrap.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
