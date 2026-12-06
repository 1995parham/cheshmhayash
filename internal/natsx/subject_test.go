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
	raw := func(_ json.RawMessage, err error) error { return err }
	many := func(_ []json.RawMessage, err error) error { return err }
	for name, err := range map[string]error{
		"StreamInfo":             raw(c.StreamInfo("a.b")),
		"UpdateStream":           raw(c.UpdateStream("*", nil)),
		"PurgeStream":            raw(c.PurgeStream(">")),
		"DeleteStream":           raw(c.DeleteStream("")),
		"ListConsumers":          raw(c.ListConsumers("a b", 0)),
		"ConsumerInfo":           raw(c.ConsumerInfo("s", "c.d")),
		"DeleteConsumer":         raw(c.DeleteConsumer("s.t", "-c")),
		"StreamLeaderStepdown":   raw(c.StreamLeaderStepdown("s.>")),
		"ConsumerLeaderStepdown": raw(c.ConsumerLeaderStepdown("s", "*")),
		"PingEndpoint":           many(c.PingEndpoint("VARZ.X")),
		"ServerEndpoint":         raw(c.ServerEndpoint("N.X", "VARZ")),
		"AccountEndpoint":        many(c.AccountEndpoint("A.>", "INFO")),
		"Reload":                 raw(c.Reload("*")),
		"LameDuck":               raw(c.LameDuck(">")),
		"Kick":                   raw(c.Kick("a b", 1)),
	} {
		if !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
	}
}
