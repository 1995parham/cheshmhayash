// Package mcp exposes cheshmhayash's NATS admin surface as a Model Context
// Protocol server, built on the official Go SDK
// (github.com/modelcontextprotocol/go-sdk). Two transports are supported:
//
//   - stdio (RunStdio) — newline-delimited JSON-RPC 2.0, what every
//     local MCP client (Claude Desktop, Cursor, Continue, …) speaks.
//   - HTTP (HTTPHandler) — the MCP Streamable HTTP transport, with
//     Mcp-Session-Id sessions (or stateless), behind an Origin check.
//
// The SDK negotiates the protocol version, handles ping, cancellation
// (notifications/cancelled) and runs tool calls concurrently. This package
// only declares the tools and runs them against natsx.
//
// The same natsx.Manager that backs the HTTP API is reused here, so tool
// calls hit NATS through the operator-configured connections.
//
// Destructive tools (purge/delete/kick/reload/lame-duck/update/stepdown) are
// only registered with write=true (`mcp --write`, CHESHMHAYASH_MCP_WRITE=1).
// Read tools are always on.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/1995parham/cheshmhayash/internal/natsx"
	"github.com/1995parham/cheshmhayash/internal/version"
)

// Server holds the tool registry and the SDK server that serves it. One
// Server may serve many sessions (stdio, or many HTTP clients).
type Server struct {
	mgr   *natsx.Manager
	log   *slog.Logger
	tools []tool
	write bool
	// chains builds decoders for subject_sample; nil until EnableSampling.
	chains ChainFactory

	sdk *sdk.Server
}

// NewServer wires the tool registry. write=true enables mutating tools.
func NewServer(mgr *natsx.Manager, log *slog.Logger, write bool) *Server {
	s := &Server{mgr: mgr, log: log, write: write}
	s.sdk = sdk.NewServer(
		&sdk.Implementation{Name: "cheshmhayash", Version: version.String()},
		&sdk.ServerOptions{
			Instructions: s.instructions(),
			Logger:       log,
			// Advertise tools only: the tool set is fixed at start, so no
			// listChanged, and no logging capability (the SDK's default).
			Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}},
		},
	)
	for _, t := range buildTools(write) {
		s.addTool(t)
	}
	return s
}

func (s *Server) instructions() string {
	base := "NATS administration server. Use tool calls to inspect servers, " +
		"accounts, streams, and consumers across the configured clusters. " +
		"Replies are the raw NATS JSON payloads."
	if !s.write {
		return base + " Read-only mode: mutating tools (reload, lame-duck, " +
			"kick, stream/consumer update/purge/delete) are not registered. " +
			"Start the server with CHESHMHAYASH_MCP_WRITE=1 to expose them."
	}
	return base + " Write mode is enabled — destructive verbs (purge, " +
		"delete, kick) require an explicit confirm=true argument."
}

// addTool registers t with the SDK through its low-level AddTool: the
// hand-written JSON Schema is sent as is, and the handler decodes the raw
// arguments itself (unknown fields are refused), so input semantics are
// the same on every transport.
func (s *Server) addTool(t tool) {
	s.tools = append(s.tools, t)
	s.sdk.AddTool(&sdk.Tool{
		Name:        t.name,
		Description: t.description,
		InputSchema: t.inputSchema,
		Annotations: t.annotations(),
	}, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		args := req.Params.Arguments
		if len(args) == 0 {
			args = []byte("{}")
		}
		return toolResult(t.handler(ctx, s, args)), nil
	})
}

// toolResult wraps a handler's reply. MCP convention: a tool failure is a
// result with isError=true so the model can react; JSON-RPC errors are for
// the protocol.
func toolResult(text string, err error) *sdk.CallToolResult {
	if err != nil {
		return &sdk.CallToolResult{
			IsError: true,
			Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}},
		}
	}
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}
}

// annotations derives the MCP tool hints. Every tool works on the
// configured NATS clusters only, a closed world.
func (t tool) annotations() *sdk.ToolAnnotations {
	closed := false
	if !t.destructive {
		return &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &closed}
	}
	destructive := true
	return &sdk.ToolAnnotations{
		DestructiveHint: &destructive,
		IdempotentHint:  t.idempotent,
		OpenWorldHint:   &closed,
	}
}

func (s *Server) findTool(name string) *tool {
	for i := range s.tools {
		if s.tools[i].name == name {
			return &s.tools[i]
		}
	}
	return nil
}

// ----- cluster resolution ---------------------------------------------

// resolveCluster fetches a cluster by name, building a friendly error if
// it is not configured. Most tools route through this.
func (s *Server) resolveCluster(name string) (*natsx.Cluster, error) {
	if name == "" {
		return nil, errors.New("cluster argument is required")
	}
	c := s.mgr.Get(name)
	if c == nil {
		names := s.mgr.Names()
		return nil, fmt.Errorf("cluster %q not configured (have: %v)", name, names)
	}
	return c, nil
}

// ----- stdio -----------------------------------------------------------

// Serve runs one MCP session over newline-delimited JSON on in/out until
// the input closes or ctx is cancelled. Returns nil on a graceful EOF.
func (s *Server) Serve(ctx context.Context, in io.ReadCloser, out io.WriteCloser) error {
	return s.run(ctx, &sdk.IOTransport{Reader: in, Writer: out})
}

// RunStdio serves one session on os.Stdin/os.Stdout until EOF. Logs must
// go to stderr: stdout is the JSON-RPC channel.
func (s *Server) RunStdio(ctx context.Context) error {
	return s.run(ctx, &sdk.StdioTransport{})
}

func (s *Server) run(ctx context.Context, t sdk.Transport) error {
	err := s.sdk.Run(ctx, t)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("mcp session: %w", err)
	}
	return nil
}
