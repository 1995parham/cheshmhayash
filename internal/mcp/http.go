package mcp

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// HTTPOptions configures the Streamable HTTP transport.
type HTTPOptions struct {
	// AllowedOrigins lists the browser origins (scheme://host[:port]) that
	// may call /mcp. A request without an Origin header is not from a
	// browser page and always passes; a request whose Origin is not listed
	// gets 403, as the MCP transport spec requires against DNS rebinding.
	AllowedOrigins []string
	// Stateless serves every request in a temporary session and sets no
	// Mcp-Session-Id, so any replica can answer any request. Use it when
	// several replicas run behind a load balancer without sticky sessions.
	Stateless bool
}

// sessionTimeout closes an HTTP session that has seen no request for this
// long, so clients that vanish without DELETE do not keep sessions forever.
const sessionTimeout = 30 * time.Minute

// HTTPHandler returns the MCP Streamable HTTP transport, to be mounted at
// /mcp. The SDK handles POST (JSON-RPC, answered as JSON or an SSE stream),
// GET (the server's SSE stream) and DELETE (end the session), the
// Mcp-Session-Id and MCP-Protocol-Version headers, and refuses a request
// that reaches a loopback address with a non-loopback Host. Authentication
// is not done here: the caller wraps the handler (auth.MCPMiddleware).
func (s *Server) HTTPHandler(opts HTTPOptions) http.Handler {
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s.sdk }, &sdk.StreamableHTTPOptions{
		Stateless:      opts.Stateless,
		Logger:         s.log,
		SessionTimeout: sessionTimeout,
	})
	return originGuard(opts.AllowedOrigins, h)
}

// originGuard refuses browser requests from an origin that is not listed.
// The SDK has no Origin allow list (its CrossOriginProtection option is
// deprecated and only covers unsafe methods), so this small middleware
// checks every method, the GET stream included.
func originGuard(allowed []string, next http.Handler) http.Handler {
	norm := make([]string, 0, len(allowed))
	for _, o := range allowed {
		if n, ok := normalizeOrigin(o); ok {
			norm = append(norm, n)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			next.ServeHTTP(w, r)
			return
		}
		if n, ok := normalizeOrigin(origin); ok && slices.Contains(norm, n) {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, "origin not allowed", http.StatusForbidden)
	})
}

// normalizeOrigin lowercases scheme and host and drops a trailing slash, so
// "HTTPS://Example.com/" matches "https://example.com". "null" and values
// that are not scheme://host[:port] do not normalize.
func normalizeOrigin(o string) (string, bool) {
	u, err := url.Parse(strings.TrimSuffix(strings.TrimSpace(o), "/"))
	if err != nil || u.Scheme == "" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.User != nil {
		return "", false
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), true
}
