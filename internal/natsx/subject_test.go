package natsx

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestValidToken(t *testing.T) {
	for _, v := range []string{"ORDERS", "-leading-dash", "a_b-c", "$G", "NB4GXY", "ünï"} {
		if err := ValidToken("stream", v); err != nil {
			t.Errorf("ValidToken(%q) = %v, want nil", v, err)
		}
	}
	for _, v := range []string{"", "a.b", "*", ">", "a b", "a\tb", "a\nb", "orders.>"} {
		if err := ValidToken("stream", v); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("ValidToken(%q) = %v, want ErrInvalidToken", v, err)
		}
	}
}

// Every method that joins a name into a subject refuses a bad one before
// it touches the connection (the zero Cluster has none).
func TestClusterMethodsRefuseInvalidTokens(t *testing.T) {
	var c Cluster
	ctx := t.Context()
	raw := func(_ json.RawMessage, err error) error { return err }
	many := func(_ []json.RawMessage, err error) error { return err }
	for name, err := range map[string]error{
		"StreamInfo":             raw(c.StreamInfo(ctx, "a.b")),
		"UpdateStream":           raw(c.UpdateStream(ctx, "*", nil)),
		"PurgeStream":            raw(c.PurgeStream(ctx, ">")),
		"DeleteStream":           raw(c.DeleteStream(ctx, "")),
		"ListConsumers":          raw(c.ListConsumers(ctx, "a b", 0)),
		"ConsumerInfo":           raw(c.ConsumerInfo(ctx, "s", "c.d")),
		"DeleteConsumer":         raw(c.DeleteConsumer(ctx, "s.t", "-c")),
		"StreamLeaderStepdown":   raw(c.StreamLeaderStepdown(ctx, "s.>")),
		"ConsumerLeaderStepdown": raw(c.ConsumerLeaderStepdown(ctx, "s", "*")),
		"PingEndpoint":           many(c.PingEndpoint(ctx, "VARZ.X")),
		"ServerEndpoint":         raw(c.ServerEndpoint(ctx, "N.X", "VARZ")),
		"AccountEndpoint":        many(c.AccountEndpoint(ctx, "A.>", "INFO")),
		"Reload":                 raw(c.Reload(ctx, "*")),
		"LameDuck":               raw(c.LameDuck(ctx, ">")),
		"Kick":                   raw(c.Kick(ctx, "a b", 1)),
	} {
		if !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
	}
}
