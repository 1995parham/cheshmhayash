package protect

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
)

func TestInfoReasonReadsMetadata(t *testing.T) {
	var p *Protector

	reply := []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","stream_name":"rides",` +
		`"name":"worker","config":{"durable_name":"worker","metadata":{"cheshmhayash.io/managed":"nack"}}}`)

	got, err := p.InfoReason("rides", "worker", reply)
	if err != nil {
		t.Fatalf("InfoReason: %v", err)
	}

	if got != "declaratively managed (metadata cheshmhayash.io/managed=nack)" {
		t.Errorf("reason = %q", got)
	}
}

func TestInfoReasonUnprotected(t *testing.T) {
	p, err := New(Config{Patterns: []Pattern{{Consumer: "tf-*"}}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	got, err := p.InfoReason("rides", "adhoc", []byte(`{"name":"adhoc","config":{"durable_name":"adhoc"}}`))
	if err != nil || got != "" {
		t.Errorf("InfoReason = %q, %v; want no reason", got, err)
	}

	got, err = p.InfoReason("rides", "tf-ledger", []byte(`{"name":"tf-ledger","config":{}}`))
	if err != nil || got != "protected by pattern */tf-*" {
		t.Errorf("InfoReason = %q, %v; want the pattern reason", got, err)
	}
}

func TestInfoReasonAPIError(t *testing.T) {
	var p *Protector

	reply := []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response",` +
		`"error":{"code":404,"err_code":10014,"description":"consumer not found"}}`)

	got, err := p.InfoReason("rides", "ghost", reply)
	if got != "" {
		t.Errorf("reason = %q, want none", got)
	}

	if !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("err = %v, want ErrConsumerNotFound", err)
	}

	var apiErr *nats.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 404 {
		t.Errorf("err = %#v, want a *nats.APIError with code 404", err)
	}
}

func TestInfoReasonBadReply(t *testing.T) {
	var p *Protector

	if _, err := p.InfoReason("rides", "worker", []byte(`not json`)); err == nil {
		t.Fatal("expected an undecodable reply to be an error")
	}
}
