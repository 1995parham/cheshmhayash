package natsx

import (
	"context"
	"encoding/json"
	"fmt"
)

// ListStreams paginates STREAM.LIST. Bound to the *connecting* account
// (so it fails with err_code 10039 when run on a $SYS connection that has
// no JetStream).
func (c *Cluster) ListStreams(ctx context.Context, offset uint64) (json.RawMessage, error) {
	payload, err := json.Marshal(map[string]uint64{"offset": offset})
	if err != nil {
		return nil, fmt.Errorf("encode list payload: %w", err)
	}
	return c.requestJSON(ctx, "$JS.API.STREAM.LIST", payload)
}

// StreamInfo returns a single stream's info.
func (c *Cluster) StreamInfo(ctx context.Context, name string) (json.RawMessage, error) {
	if err := ValidToken("stream", name); err != nil {
		return nil, err
	}
	return c.requestJSON(ctx, "$JS.API.STREAM.INFO."+name, nil)
}

// UpdateStream PUTs a new StreamConfig. The payload must be a full config —
// NATS rejects partial updates. Some fields cannot change without recreate
// (storage, retention, etc.).
func (c *Cluster) UpdateStream(ctx context.Context, name string, config json.RawMessage) (json.RawMessage, error) {
	if err := ValidToken("stream", name); err != nil {
		return nil, err
	}
	return c.requestJSON(ctx, "$JS.API.STREAM.UPDATE."+name, config)
}

// PurgeStream drops every message from a stream (config and consumers stay).
func (c *Cluster) PurgeStream(ctx context.Context, name string) (json.RawMessage, error) {
	if err := ValidToken("stream", name); err != nil {
		return nil, err
	}
	return c.requestJSON(ctx, "$JS.API.STREAM.PURGE."+name, nil)
}

// DeleteStream removes the stream entirely.
func (c *Cluster) DeleteStream(ctx context.Context, name string) (json.RawMessage, error) {
	if err := ValidToken("stream", name); err != nil {
		return nil, err
	}
	return c.requestJSON(ctx, "$JS.API.STREAM.DELETE."+name, nil)
}

// ListConsumers paginates CONSUMER.LIST for a stream.
func (c *Cluster) ListConsumers(ctx context.Context, stream string, offset uint64) (json.RawMessage, error) {
	if err := ValidToken("stream", stream); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(map[string]uint64{"offset": offset})
	if err != nil {
		return nil, fmt.Errorf("encode list payload: %w", err)
	}
	return c.requestJSON(ctx, "$JS.API.CONSUMER.LIST."+stream, payload)
}

// ConsumerInfo returns one consumer's info.
func (c *Cluster) ConsumerInfo(ctx context.Context, stream, consumer string) (json.RawMessage, error) {
	if err := validStreamConsumer(stream, consumer); err != nil {
		return nil, err
	}
	return c.requestJSON(ctx, fmt.Sprintf("$JS.API.CONSUMER.INFO.%s.%s", stream, consumer), nil)
}

// DeleteConsumer removes a consumer.
func (c *Cluster) DeleteConsumer(ctx context.Context, stream, consumer string) (json.RawMessage, error) {
	if err := validStreamConsumer(stream, consumer); err != nil {
		return nil, err
	}
	return c.requestJSON(ctx, fmt.Sprintf("$JS.API.CONSUMER.DELETE.%s.%s", stream, consumer), nil)
}

// MetaLeaderStepdown asks the JetStream meta-cluster leader to step down
// and trigger a re-election. Subject: $JS.API.META.LEADER.STEPDOWN.
// Useful for moving the meta leader off a node before drain/upgrade.
func (c *Cluster) MetaLeaderStepdown(ctx context.Context) (json.RawMessage, error) {
	return c.requestJSON(ctx, "$JS.API.META.LEADER.STEPDOWN", nil)
}

// StreamLeaderStepdown forces a raft re-election for the named stream.
// Subject: $JS.API.STREAM.LEADER.STEPDOWN.<stream>.
func (c *Cluster) StreamLeaderStepdown(ctx context.Context, name string) (json.RawMessage, error) {
	if err := ValidToken("stream", name); err != nil {
		return nil, err
	}
	return c.requestJSON(ctx, "$JS.API.STREAM.LEADER.STEPDOWN."+name, nil)
}

// ConsumerLeaderStepdown forces a raft re-election for the named consumer
// (only meaningful on replicated/durable consumers).
// Subject: $JS.API.CONSUMER.LEADER.STEPDOWN.<stream>.<consumer>.
func (c *Cluster) ConsumerLeaderStepdown(ctx context.Context, stream, consumer string) (json.RawMessage, error) {
	if err := validStreamConsumer(stream, consumer); err != nil {
		return nil, err
	}
	return c.requestJSON(ctx, fmt.Sprintf("$JS.API.CONSUMER.LEADER.STEPDOWN.%s.%s", stream, consumer), nil)
}

// JSMOverview asks every server for a full JetStream report via
// $SYS.REQ.SERVER.PING.JSZ with {accounts, streams, consumer, config, raft}.
// With a system-account connection this yields cluster-wide visibility into
// every account, stream, and consumer the cluster knows about.
func (c *Cluster) JSMOverview(ctx context.Context) ([]json.RawMessage, error) {
	payload, err := json.Marshal(map[string]bool{
		"accounts": true,
		"streams":  true,
		"consumer": true,
		"config":   true,
		"raft":     true,
	})
	if err != nil {
		return nil, fmt.Errorf("encode overview payload: %w", err)
	}
	return c.discover(ctx, "$SYS.REQ.SERVER.PING.JSZ", payload, c.discoveryTimeout)
}
