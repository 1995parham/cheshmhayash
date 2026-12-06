package protect

import (
	"encoding/json"
	"fmt"

	"github.com/nats-io/nats.go"
)

// consumerInfoReply is the part of a $JS.API.CONSUMER.INFO reply that the
// veto reads: the consumer's metadata, or the API error sent in its place.
type consumerInfoReply struct {
	Error  *nats.APIError `json:"error,omitempty"`
	Config struct {
		Metadata map[string]string `json:"metadata,omitempty"`
	} `json:"config"`
}

// InfoReason is Reason for a raw $JS.API.CONSUMER.INFO reply, for callers
// that pass NATS replies through without decoding them (the dashboard and
// the MCP server). It returns the protect reason, or "" when cheshmhayash may
// delete the consumer.
//
// When the reply carries a JetStream API error (the consumer does not exist,
// the account has no JetStream, a permission is missing), InfoReason returns
// it as a *nats.APIError, so errors.Is(err, nats.ErrConsumerNotFound) works.
// A reply it cannot decode is an error too. On any error the caller must not
// delete, because the veto was not checked.
func (p *Protector) InfoReason(stream, consumer string, reply []byte) (string, error) {
	var info consumerInfoReply
	if err := json.Unmarshal(reply, &info); err != nil {
		return "", fmt.Errorf("decode consumer info for %s/%s: %w", stream, consumer, err)
	}

	if info.Error != nil {
		return "", info.Error
	}

	return p.Reason(stream, consumer, info.Config.Metadata), nil
}
