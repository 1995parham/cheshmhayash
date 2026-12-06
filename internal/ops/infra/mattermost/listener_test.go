package mattermost

import (
	"reflect"
	"testing"
	"time"
)

// The backoff grows while sessions keep failing fast, and a healthy session
// starts the next reconnect from the floor again instead of from the
// ceiling an earlier outage reached.
func TestBackoff(t *testing.T) {
	t.Parallel()

	b := backoffFloor
	for range 10 {
		b = nextBackoff(b)
	}

	if b != backoffCeiling {
		t.Fatalf("backoff after 10 failures = %s, want ceiling %s", b, backoffCeiling)
	}

	if got := resetBackoff(b, time.Second); got != backoffCeiling {
		t.Errorf("short session reset backoff to %s, want it kept at %s", got, backoffCeiling)
	}

	if got := resetBackoff(b, healthySession); got != backoffFloor {
		t.Errorf("healthy session left backoff at %s, want floor %s", got, backoffFloor)
	}
}

func TestMatchTrigger(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		trigger string
		msg     string
		want    []string
		ok      bool
	}{
		{"miss", "!cheshmhayash", "hi all", nil, false},
		{"bang plain", "!cheshmhayash", "!cheshmhayash help", []string{"help"}, true},
		{"leading space", "!cheshmhayash", "  !cheshmhayash list  ", []string{"list"}, true},
		{"multi arg", "!cheshmhayash", "!cheshmhayash show foo", []string{"show", "foo"}, true},
		{"empty after trigger", "!cheshmhayash", "!cheshmhayash", []string{}, true},
		{"trigger as substring not at start", "!cheshmhayash", "hey !cheshmhayash", nil, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			argv, ok := matchTrigger(c.trigger, c.msg)
			if ok != c.ok {
				t.Fatalf("ok=%v want %v", ok, c.ok)
			}

			if !ok {
				return
			}

			if len(argv) == 0 && len(c.want) == 0 {
				return
			}

			if !reflect.DeepEqual(argv, c.want) {
				t.Fatalf("argv=%v want %v", argv, c.want)
			}
		})
	}
}

func TestWebsocketURL(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"https://chat.example.com":     "wss://chat.example.com",
		"http://chat.example.com:8065": "ws://chat.example.com:8065",
		"wss://already.set":            "wss://already.set",
	}

	for in, want := range cases {
		if got := websocketURL(in); got != want {
			t.Errorf("%s → %s, want %s", in, got, want)
		}
	}
}
