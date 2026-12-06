package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/1995parham/cheshmhayash/internal/health"
	"github.com/1995parham/cheshmhayash/internal/natsx"
	"github.com/1995parham/cheshmhayash/internal/ops/protect"
)

// tool is one MCP tool entry: the JSON-Schema the client sees plus the
// handler that runs against natsx. Handlers return the text payload sent
// back to the model (already valid JSON in our case).
//
// destructive marks a tool that changes the cluster (destructiveHint);
// every other tool is read-only (readOnlyHint). idempotent marks a
// destructive tool that has no further effect when repeated.
type tool struct {
	name        string
	description string
	inputSchema map[string]any
	handler     func(ctx context.Context, s *Server, args json.RawMessage) (string, error)
	destructive bool
	idempotent  bool
}

func buildTools(write bool) []tool {
	tools := []tool{
		// ----- meta / cluster ------------------------------------------
		{
			name:        "cluster_list",
			description: "List the configured NATS cluster names this server can reach.",
			inputSchema: schema(nil, nil),
			handler:     toolClusterList,
		},

		// ----- $SYS.REQ.SERVER (admin / read) --------------------------
		{
			name: "server_ping",
			description: "Fan-out $SYS.REQ.SERVER.PING and return every server's reply. " +
				"Use this to enumerate servers in a cluster.",
			inputSchema: schema(map[string]any{
				"cluster": stringProp("Configured cluster name. See cluster_list."),
			}, []string{"cluster"}),
			handler: toolServerPing,
		},
		{
			name: "server_ping_endpoint",
			description: "Fan-out $SYS.REQ.SERVER.PING.<endpoint>. Endpoint is one of " +
				strings.Join(natsx.ServerEndpoints, ", ") +
				" (case-insensitive). VARZ for config/uptime, CONNZ for clients, " +
				"JSZ for JetStream, HEALTHZ for liveness.",
			inputSchema: schema(map[string]any{
				"cluster":  stringProp("Configured cluster name."),
				"endpoint": enumProp("Monitoring endpoint suffix.", natsx.ServerEndpoints),
			}, []string{"cluster", "endpoint"}),
			handler: toolServerPingEndpoint,
		},
		{
			name: "server_endpoint",
			description: "Targeted $SYS.REQ.SERVER.<id>.<endpoint>. Returns one reply " +
				"from the named server (typically the server_id from server_ping).",
			inputSchema: schema(map[string]any{
				"cluster":   stringProp("Configured cluster name."),
				"server_id": stringProp("NATS server_id (UUID-ish; see server_ping)."),
				"endpoint":  enumProp("Monitoring endpoint suffix.", natsx.ServerEndpoints),
			}, []string{"cluster", "server_id", "endpoint"}),
			handler: toolServerEndpoint,
		},
		{
			name: "account_endpoint",
			description: "Fan-out $SYS.REQ.ACCOUNT.<account>.<endpoint>. Endpoint is one of " +
				strings.Join(natsx.AccountEndpoints, ", ") +
				". Requires a system-account connection.",
			inputSchema: schema(map[string]any{
				"cluster":  stringProp("Configured cluster name."),
				"account":  stringProp("Account name (e.g. $G, $SYS, your tenant)."),
				"endpoint": enumProp("Account endpoint suffix.", natsx.AccountEndpoints),
			}, []string{"cluster", "account", "endpoint"}),
			handler: toolAccountEndpoint,
		},

		// ----- $JS.API (JetStream / read) ------------------------------
		{
			name: "jsm_overview",
			description: "Cluster-wide JetStream overview — fans out " +
				"$SYS.REQ.SERVER.PING.JSZ with accounts/streams/consumer/config/raft=true. " +
				"One reply per server. Heavy payload on busy clusters.",
			inputSchema: schema(map[string]any{
				"cluster": stringProp("Configured cluster name."),
			}, []string{"cluster"}),
			handler: toolJSMOverview,
		},
		{
			name: "jetstream_health",
			description: "Find JetStream assets that misbehave, from one JSZ fan-out: stale consumers " +
				"(a backlog and no ack for min_idle), consumers at max_ack_pending, streams with no limits " +
				"or near max_bytes/max_msgs, Raft groups without a leader or with offline or lagging replicas, " +
				"ghost peers, and the stream placement per server. Findings come most severe first.",
			inputSchema: schema(map[string]any{
				"cluster":     stringProp("Configured cluster name."),
				"min_idle":    stringProp("Go duration a consumer goes without an ack before it can be stale; default 24h."),
				"min_pending": intProp("Smallest backlog that makes an idle consumer stale; default 1."),
			}, []string{"cluster"}),
			handler: toolJetStreamHealth,
		},
		{
			name:        "stream_list",
			description: "Paginated $JS.API.STREAM.LIST for the account the cluster's credentials are bound to.",
			inputSchema: schema(map[string]any{
				"cluster": stringProp("Configured cluster name."),
				"offset":  intProp("Pagination offset; defaults to 0."),
			}, []string{"cluster"}),
			handler: toolStreamList,
		},
		{
			name:        "stream_info",
			description: "$JS.API.STREAM.INFO.<stream> — full stream state including replicas, consumers, and storage.",
			inputSchema: schema(map[string]any{
				"cluster": stringProp("Configured cluster name."),
				"stream":  stringProp("Stream name."),
			}, []string{"cluster", "stream"}),
			handler: toolStreamInfo,
		},
		{
			name:        "consumer_list",
			description: "Paginated $JS.API.CONSUMER.LIST.<stream>.",
			inputSchema: schema(map[string]any{
				"cluster": stringProp("Configured cluster name."),
				"stream":  stringProp("Stream name."),
				"offset":  intProp("Pagination offset; defaults to 0."),
			}, []string{"cluster", "stream"}),
			handler: toolConsumerList,
		},
		{
			name:        "consumer_info",
			description: "$JS.API.CONSUMER.INFO.<stream>.<consumer> — durable name, ack pending, redeliveries.",
			inputSchema: schema(map[string]any{
				"cluster":  stringProp("Configured cluster name."),
				"stream":   stringProp("Stream name."),
				"consumer": stringProp("Consumer name."),
			}, []string{"cluster", "stream", "consumer"}),
			handler: toolConsumerInfo,
		},
	}

	if !write {
		return tools
	}

	// ----- mutating tools (gated by CHESHMHAYASH_MCP_WRITE) -----------
	tools = append(tools,
		tool{
			name:        "server_reload",
			destructive: true,
			description: "Trigger a config reload on a single server ($SYS.REQ.SERVER.<id>.RELOAD).",
			inputSchema: schema(map[string]any{
				"cluster":   stringProp("Configured cluster name."),
				"server_id": stringProp("Target server_id."),
			}, []string{"cluster", "server_id"}),
			handler: toolServerReload,
		},
		tool{
			name:        "server_lame_duck",
			destructive: true,
			idempotent:  true,
			description: "Place a server into lame-duck mode (graceful drain). " +
				"Connections move off to peers; new ones are refused.",
			inputSchema: schema(map[string]any{
				"cluster":   stringProp("Configured cluster name."),
				"server_id": stringProp("Target server_id."),
				"confirm":   confirmProp(),
			}, []string{"cluster", "server_id", "confirm"}),
			handler: toolServerLameDuck,
		},
		tool{
			name:        "server_kick",
			destructive: true,
			description: "Forcibly disconnect one client by CID ($SYS.REQ.SERVER.<id>.KICK).",
			inputSchema: schema(map[string]any{
				"cluster":   stringProp("Configured cluster name."),
				"server_id": stringProp("Target server_id."),
				"cid":       intProp("Client connection id from CONNZ."),
				"confirm":   confirmProp(),
			}, []string{"cluster", "server_id", "cid", "confirm"}),
			handler: toolServerKick,
		},
		tool{
			name:        "stream_update",
			destructive: true,
			idempotent:  true,
			description: "PUT a full StreamConfig to $JS.API.STREAM.UPDATE.<stream>. " +
				"NATS rejects partial updates — pass the entire config. Some fields " +
				"(storage, retention) cannot be changed without recreate.",
			inputSchema: schema(map[string]any{
				"cluster": stringProp("Configured cluster name."),
				"stream":  stringProp("Stream name (must match config.name if present)."),
				"config":  objectProp("Full StreamConfig JSON object."),
			}, []string{"cluster", "stream", "config"}),
			handler: toolStreamUpdate,
		},
		tool{
			name:        "stream_purge",
			destructive: true,
			description: "Drop every message from a stream ($JS.API.STREAM.PURGE). Config and consumers stay.",
			inputSchema: schema(map[string]any{
				"cluster": stringProp("Configured cluster name."),
				"stream":  stringProp("Stream name."),
				"confirm": confirmProp(),
			}, []string{"cluster", "stream", "confirm"}),
			handler: toolStreamPurge,
		},
		tool{
			name:        "stream_delete",
			destructive: true,
			idempotent:  true,
			description: "Delete a stream entirely ($JS.API.STREAM.DELETE). Irreversible.",
			inputSchema: schema(map[string]any{
				"cluster": stringProp("Configured cluster name."),
				"stream":  stringProp("Stream name."),
				"confirm": confirmProp(),
			}, []string{"cluster", "stream", "confirm"}),
			handler: toolStreamDelete,
		},
		tool{
			name:        "consumer_delete",
			destructive: true,
			idempotent:  true,
			description: "Delete a consumer ($JS.API.CONSUMER.DELETE).",
			inputSchema: schema(map[string]any{
				"cluster":  stringProp("Configured cluster name."),
				"stream":   stringProp("Stream name."),
				"consumer": stringProp("Consumer name."),
				"confirm":  confirmProp(),
			}, []string{"cluster", "stream", "consumer", "confirm"}),
			handler: toolConsumerDelete,
		},
		tool{
			name:        "meta_stepdown",
			destructive: true,
			description: "Force the JetStream meta-cluster leader to step down " +
				"($JS.API.META.LEADER.STEPDOWN). Triggers a re-election. " +
				"Useful before draining the current meta-leader node.",
			inputSchema: schema(map[string]any{
				"cluster": stringProp("Configured cluster name."),
				"confirm": confirmProp(),
			}, []string{"cluster", "confirm"}),
			handler: toolMetaStepdown,
		},
		tool{
			name:        "stream_stepdown",
			destructive: true,
			description: "Force a stream's raft leader to step down " +
				"($JS.API.STREAM.LEADER.STEPDOWN.<stream>). Only meaningful " +
				"on R3+ streams.",
			inputSchema: schema(map[string]any{
				"cluster": stringProp("Configured cluster name."),
				"stream":  stringProp("Stream name."),
				"confirm": confirmProp(),
			}, []string{"cluster", "stream", "confirm"}),
			handler: toolStreamStepdown,
		},
		tool{
			name:        "consumer_stepdown",
			destructive: true,
			description: "Force a consumer's raft leader to step down " +
				"($JS.API.CONSUMER.LEADER.STEPDOWN.<stream>.<consumer>). " +
				"Only meaningful on replicated/durable consumers.",
			inputSchema: schema(map[string]any{
				"cluster":  stringProp("Configured cluster name."),
				"stream":   stringProp("Stream name."),
				"consumer": stringProp("Consumer name."),
				"confirm":  confirmProp(),
			}, []string{"cluster", "stream", "consumer", "confirm"}),
			handler: toolConsumerStepdown,
		},
	)
	return tools
}

// ----- schema helpers --------------------------------------------------

func schema(properties map[string]any, required []string) map[string]any {
	if properties == nil {
		properties = map[string]any{}
	}
	out := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func stringProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "minimum": 0, "description": desc}
}

func objectProp(desc string) map[string]any {
	return map[string]any{"type": "object", "description": desc, "additionalProperties": true}
}

func enumProp(desc string, values []string) map[string]any {
	vs := make([]any, 0, len(values))
	for _, v := range values {
		vs = append(vs, v)
	}
	return map[string]any{"type": "string", "description": desc, "enum": vs}
}

func confirmProp() map[string]any {
	return map[string]any{
		"type":  "boolean",
		"const": true,
		"description": "Must be true to actually run the destructive action. " +
			"Acts as the same safety gate as ?confirm=true on the HTTP API.",
	}
}

// ----- shared decode helpers ------------------------------------------

func decodeArgs(args json.RawMessage, into any) error {
	if len(args) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("decode arguments: %w", err)
	}
	return nil
}

// rawArray collapses a slice of raw replies into a single JSON array
// string, mirroring writeRawArray in the HTTP handler.
func rawArray(items []json.RawMessage) string {
	if len(items) == 0 {
		return "[]"
	}
	var b strings.Builder
	b.WriteByte('[')
	for i, it := range items {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(it)
	}
	b.WriteByte(']')
	return b.String()
}

// ----- tool implementations --------------------------------------------

func toolClusterList(_ context.Context, s *Server, _ json.RawMessage) (string, error) {
	names := s.mgr.Names()
	buf, err := json.Marshal(names)
	if err != nil {
		return "", err
	}
	return string(buf), nil
}

type clusterArg struct {
	Cluster string `json:"cluster"`
}

func toolServerPing(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a clusterArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.Ping(ctx)
	if err != nil {
		return "", err
	}
	return rawArray(out), nil
}

type pingEndpointArg struct {
	Cluster  string `json:"cluster"`
	Endpoint string `json:"endpoint"`
}

func toolServerPingEndpoint(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a pingEndpointArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if !natsx.IsServerEndpoint(a.Endpoint) {
		return "", fmt.Errorf("unknown endpoint %q; valid: %s", a.Endpoint, strings.Join(natsx.ServerEndpoints, ", "))
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.PingEndpoint(ctx, a.Endpoint)
	if err != nil {
		return "", err
	}
	return rawArray(out), nil
}

type serverEndpointArg struct {
	Cluster  string `json:"cluster"`
	ServerID string `json:"server_id"`
	Endpoint string `json:"endpoint"`
}

func toolServerEndpoint(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a serverEndpointArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if a.ServerID == "" {
		return "", errors.New("server_id is required")
	}
	if !natsx.IsServerEndpoint(a.Endpoint) {
		return "", fmt.Errorf("unknown endpoint %q; valid: %s", a.Endpoint, strings.Join(natsx.ServerEndpoints, ", "))
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.ServerEndpoint(ctx, a.ServerID, a.Endpoint)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type accountEndpointArg struct {
	Cluster  string `json:"cluster"`
	Account  string `json:"account"`
	Endpoint string `json:"endpoint"`
}

func toolAccountEndpoint(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a accountEndpointArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if a.Account == "" {
		return "", errors.New("account is required")
	}
	if !natsx.IsAccountEndpoint(a.Endpoint) {
		return "", fmt.Errorf("unknown endpoint %q; valid: %s", a.Endpoint, strings.Join(natsx.AccountEndpoints, ", "))
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.AccountEndpoint(ctx, a.Account, a.Endpoint)
	if err != nil {
		return "", err
	}
	return rawArray(out), nil
}

func toolJSMOverview(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a clusterArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.JSMOverview(ctx)
	if err != nil {
		return "", err
	}
	return rawArray(out), nil
}

type healthArg struct {
	Cluster    string `json:"cluster"`
	MinIdle    string `json:"min_idle"`
	MinPending *int64 `json:"min_pending"`
}

func toolJetStreamHealth(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a healthArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	opts := health.DefaultOptions()
	if a.MinIdle != "" {
		d, err := time.ParseDuration(a.MinIdle)
		if err != nil {
			return "", fmt.Errorf("min_idle: %w", err)
		}
		opts.MinIdle = d
	}
	if a.MinPending != nil {
		opts.MinPending = *a.MinPending
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.JSMOverview(ctx)
	if err != nil {
		return "", err
	}
	rep, err := health.Analyze([]byte(rawArray(out)), time.Now(), opts)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(rep)
	if err != nil {
		return "", fmt.Errorf("encode report: %w", err)
	}
	return string(b), nil
}

type streamListArg struct {
	Cluster string `json:"cluster"`
	Offset  uint64 `json:"offset"`
}

func toolStreamList(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a streamListArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.ListStreams(ctx, a.Offset)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type streamArg struct {
	Cluster string `json:"cluster"`
	Stream  string `json:"stream"`
}

func toolStreamInfo(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a streamArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if a.Stream == "" {
		return "", errors.New("stream is required")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.StreamInfo(ctx, a.Stream)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type consumerListArg struct {
	Cluster string `json:"cluster"`
	Stream  string `json:"stream"`
	Offset  uint64 `json:"offset"`
}

func toolConsumerList(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a consumerListArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if a.Stream == "" {
		return "", errors.New("stream is required")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.ListConsumers(ctx, a.Stream, a.Offset)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type consumerArg struct {
	Cluster  string `json:"cluster"`
	Stream   string `json:"stream"`
	Consumer string `json:"consumer"`
}

func toolConsumerInfo(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a consumerArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if a.Stream == "" || a.Consumer == "" {
		return "", errors.New("stream and consumer are required")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.ConsumerInfo(ctx, a.Stream, a.Consumer)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// ----- mutating tools -------------------------------------------------

type serverIDArg struct {
	Cluster  string `json:"cluster"`
	ServerID string `json:"server_id"`
}

func toolServerReload(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a serverIDArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if a.ServerID == "" {
		return "", errors.New("server_id is required")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.Reload(ctx, a.ServerID)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type serverIDConfirmArg struct {
	Cluster  string `json:"cluster"`
	ServerID string `json:"server_id"`
	Confirm  bool   `json:"confirm"`
}

func toolServerLameDuck(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a serverIDConfirmArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if !a.Confirm {
		return "", errors.New("confirm must be true to lame-duck a server")
	}
	if a.ServerID == "" {
		return "", errors.New("server_id is required")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.LameDuck(ctx, a.ServerID)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type kickArg struct {
	Cluster  string `json:"cluster"`
	ServerID string `json:"server_id"`
	CID      uint64 `json:"cid"`
	Confirm  bool   `json:"confirm"`
}

func toolServerKick(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a kickArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if !a.Confirm {
		return "", errors.New("confirm must be true to kick a client")
	}
	if a.ServerID == "" || a.CID == 0 {
		return "", errors.New("server_id and cid are required")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.Kick(ctx, a.ServerID, a.CID)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type streamUpdateArg struct {
	Cluster string                     `json:"cluster"`
	Stream  string                     `json:"stream"`
	Config  map[string]json.RawMessage `json:"config"`
}

func toolStreamUpdate(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a streamUpdateArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if a.Stream == "" || a.Config == nil {
		return "", errors.New("stream and config are required")
	}
	if rawName, ok := a.Config["name"]; ok {
		var n string
		if err := json.Unmarshal(rawName, &n); err != nil {
			return "", errors.New("config.name must be a string")
		}
		if n != a.Stream {
			return "", fmt.Errorf("config.name %q does not match stream %q", n, a.Stream)
		}
	} else {
		// Stream is a plain identifier; a quoted string is valid JSON, so we
		// skip json.Marshal (which can't fail here anyway).
		a.Config["name"] = json.RawMessage(strconv.Quote(a.Stream))
	}
	payload, err := json.Marshal(a.Config)
	if err != nil {
		return "", fmt.Errorf("re-encode config: %w", err)
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.UpdateStream(ctx, a.Stream, payload)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type streamConfirmArg struct {
	Cluster string `json:"cluster"`
	Stream  string `json:"stream"`
	Confirm bool   `json:"confirm"`
}

func toolStreamPurge(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a streamConfirmArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if !a.Confirm {
		return "", errors.New("confirm must be true to purge a stream")
	}
	if a.Stream == "" {
		return "", errors.New("stream is required")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.PurgeStream(ctx, a.Stream)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func toolStreamDelete(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a streamConfirmArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if !a.Confirm {
		return "", errors.New("confirm must be true to delete a stream")
	}
	if a.Stream == "" {
		return "", errors.New("stream is required")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.DeleteStream(ctx, a.Stream)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type consumerConfirmArg struct {
	Cluster  string `json:"cluster"`
	Stream   string `json:"stream"`
	Consumer string `json:"consumer"`
	Confirm  bool   `json:"confirm"`
}

func toolConsumerDelete(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a consumerConfirmArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if !a.Confirm {
		return "", errors.New("confirm must be true to delete a consumer")
	}
	if a.Stream == "" || a.Consumer == "" {
		return "", errors.New("stream and consumer are required")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	// The ops/protect veto with the default rules, as on the dashboard: a
	// consumer that NACK, Terraform or GitOps owns is refused, no override.
	info, err := c.ConsumerInfo(ctx, a.Stream, a.Consumer)
	if err != nil {
		return "", err
	}
	reason, err := new(protect.Protector).InfoReason(a.Stream, a.Consumer, info)
	if err != nil {
		return "", fmt.Errorf("consumer %s/%s: %w", a.Stream, a.Consumer, err)
	}
	if reason != "" {
		return "", fmt.Errorf("consumer %s/%s is protected: %s; delete it where it is declared", a.Stream, a.Consumer, reason)
	}
	out, err := c.DeleteConsumer(ctx, a.Stream, a.Consumer)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type clusterConfirmArg struct {
	Cluster string `json:"cluster"`
	Confirm bool   `json:"confirm"`
}

func toolMetaStepdown(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a clusterConfirmArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if !a.Confirm {
		return "", errors.New("confirm must be true to step down the meta leader")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.MetaLeaderStepdown(ctx)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func toolStreamStepdown(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a streamConfirmArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if !a.Confirm {
		return "", errors.New("confirm must be true to step down a stream leader")
	}
	if a.Stream == "" {
		return "", errors.New("stream is required")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.StreamLeaderStepdown(ctx, a.Stream)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func toolConsumerStepdown(ctx context.Context, s *Server, args json.RawMessage) (string, error) {
	var a consumerConfirmArg
	if err := decodeArgs(args, &a); err != nil {
		return "", err
	}
	if !a.Confirm {
		return "", errors.New("confirm must be true to step down a consumer leader")
	}
	if a.Stream == "" || a.Consumer == "" {
		return "", errors.New("stream and consumer are required")
	}
	c, err := s.resolveCluster(a.Cluster)
	if err != nil {
		return "", err
	}
	out, err := c.ConsumerLeaderStepdown(ctx, a.Stream, a.Consumer)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
