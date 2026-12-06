package handler

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/codec"
	"github.com/1995parham/cheshmhayash/internal/config"
	"github.com/1995parham/cheshmhayash/internal/natsx"
	"github.com/1995parham/cheshmhayash/internal/schema"
)

type tapFixture struct {
	srv *httptest.Server
	pub *nats.Conn
	// header is sent with every tap request.
	header http.Header
}

func newTapFixture(t *testing.T, cfg Tap) *tapFixture {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	ns := natstest.RunServer(&opts)
	t.Cleanup(ns.Shutdown)

	mgr, err := natsx.NewManager(t.Context(), []config.NATS{{Name: "local", URL: ns.ClientURL()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)

	cfg.Chains = func(force string) (codec.Chain, error) {
		if force != "" {
			return nil, fmt.Errorf("%w: %s", schema.ErrNotFound, force)
		}
		return codec.DefaultFallbacks(), nil
	}
	h := Mux(mgr, nil, Options{API: true, Tap: &cfg}, slog.New(slog.DiscardHandler), nil)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	pub, err := nats.Connect(ns.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pub.Close)
	return &tapFixture{srv: srv, pub: pub}
}

type sseEvent struct {
	name string
	data string
}

// open starts a tap and returns its HTTP status and its events. The events
// channel closes when the stream ends; open owns the response body.
func (f *tapFixture) open(ctx context.Context, t *testing.T, subject string) (<-chan sseEvent, int) {
	t.Helper()
	return f.openQuery(ctx, t, url.Values{"subject": {subject}})
}

// openQuery is open with the whole query string of the tap request.
func (f *tapFixture) openQuery(ctx context.Context, t *testing.T, query url.Values) (<-chan sseEvent, int) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		f.srv.URL+"/api/tap/clusters/local/stream?"+query.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(req.Header, f.header)
	resp, err := http.DefaultClient.Do(req) //nolint:bodyclose // closed below, or by the reader goroutine for a 200
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan sseEvent, 1024)
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		close(events)
		return events, resp.StatusCode
	}
	go func() {
		defer close(events)
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			case line == "" && ev.name != "":
				events <- ev
				ev = sseEvent{}
			}
		}
	}()
	return events, resp.StatusCode
}

// publishUntil keeps publishing until stop closes, so the tap's
// subscription receives messages whenever it is ready.
func publishUntil(nc *nats.Conn, stop <-chan struct{}, subject string, data []byte) {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			_ = nc.Publish(subject, data)
		}
	}
}

func TestTapStreamsDecodedMessages(t *testing.T) {
	f := newTapFixture(t, Tap{Allow: []string{"demo.>"}, MaxRate: 1000, MaxDuration: time.Minute, MaxTaps: 2})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	events, status := f.open(ctx, t, "demo.*")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	stop := make(chan struct{})
	defer close(stop)
	go publishUntil(f.pub, stop, "demo.a", []byte(`{"n":1}`))

	for ev := range events {
		if ev.name != "message" {
			continue
		}
		var m tapEvent
		if err := json.Unmarshal([]byte(ev.data), &m); err != nil {
			t.Fatalf("event %q: %v", ev.data, err)
		}
		if m.Subject != "demo.a" || m.Format != codec.FormatJSON || string(m.Payload) != `{"n":1}` || m.Seq < 1 {
			t.Fatalf("event = %+v", m)
		}
		return
	}
	t.Fatal("no message event")
}

func TestTapRateLimitAndEnd(t *testing.T) {
	f := newTapFixture(t, Tap{MaxRate: 1, MaxDuration: 2500 * time.Millisecond, MaxTaps: 2})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	events, status := f.open(ctx, t, "flood")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	stop := make(chan struct{})
	defer close(stop)
	go publishUntil(f.pub, stop, "flood", []byte("x"))

	var sent int
	var skipped int64
	var ended bool
	for ev := range events {
		switch ev.name {
		case "message":
			sent++
		case "stats":
			var st tapStats
			if err := json.Unmarshal([]byte(ev.data), &st); err != nil {
				t.Fatal(err)
			}
			skipped = st.Skipped
		case "end":
			ended = strings.Contains(ev.data, "max_duration")
		}
	}
	if !ended {
		t.Error("no end event with max_duration")
	}
	if sent > 4 {
		t.Errorf("sent %d messages in 2.5 s at max_rate 1", sent)
	}
	if skipped == 0 {
		t.Error("no message was counted as skipped")
	}
}

func TestTapRejects(t *testing.T) {
	f := newTapFixture(t, Tap{
		Allow: []string{"ride.>"}, MaxRate: 10, MaxDuration: time.Minute, MaxTaps: 1,
		Schemas: TapSchemas{
			TypeHeader: "Proto-Type",
			Sources:    []TapSchemaSource{{Name: "ride", Type: "proto_dir", Path: "proto", Repository: "https://git.example/ride-proto", Messages: 3}},
			Subjects:   []TapSubjectRule{{Match: "ride.accepted", Message: "ride:ride.v1.Accepted"}},
		},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	for subject, want := range map[string]int{
		"driver.status": http.StatusForbidden,  // not in the allow list
		">":             http.StatusForbidden,  // wider than the allow list
		"ride..x":       http.StatusBadRequest, // not a valid subject
	} {
		if _, status := f.open(ctx, t, subject); status != want {
			t.Errorf("subject %q: status = %d, want %d", subject, status, want)
		}
	}

	// A type the schema registry does not hold is refused before the tap opens.
	if _, status := f.openQuery(ctx, t, url.Values{"subject": {"ride.accepted"}, "type": {"x.Unknown"}}); status != http.StatusBadRequest {
		t.Errorf("unknown type: status = %d, want 400", status)
	}

	// MaxTaps is 1: a second open tap is refused.
	if _, status := f.open(ctx, t, "ride.accepted"); status != http.StatusOK {
		t.Fatalf("first tap: status = %d", status)
	}
	if _, status := f.open(ctx, t, "ride.finished"); status != http.StatusTooManyRequests {
		t.Errorf("second tap: status = %d, want 429", status)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.srv.URL+"/api/tap/config", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body tapConfigBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if !body.CanTap || body.MaxRate != 10 || len(body.Allow) != 1 {
		t.Errorf("config = %+v", body)
	}
	if len(body.Schemas.Sources) != 1 || body.Schemas.Sources[0].Repository != "https://git.example/ride-proto" ||
		len(body.Schemas.Subjects) != 1 || body.Schemas.TypeHeader != "Proto-Type" {
		t.Errorf("schemas = %+v", body.Schemas)
	}
}

// TestTapAccounts runs a server with an application account and a system
// account. The cluster logs in to the system account, as the dashboard
// needs for $SYS requests, and sees no application message; the tap
// account "apps" logs in to the application account and sees them.
// newAccountsFixture runs a server with an application account (APP,
// user app) and a system account (SYS, user admin). The cluster logs in as
// admin and has the tap account "apps"; the publisher is in APP.
func newAccountsFixture(t *testing.T, cfg Tap) *tapFixture {
	t.Helper()
	conf := filepath.Join(t.TempDir(), "nats.conf")
	if err := os.WriteFile(conf, []byte(`
listen: 127.0.0.1:-1
accounts: {
  APP: { users: [{user: app, password: app}] }
  SYS: { users: [{user: admin, password: admin}] }
}
system_account: SYS
`), 0o600); err != nil {
		t.Fatal(err)
	}
	ns, _ := natstest.RunServerWithConfig(conf)
	t.Cleanup(ns.Shutdown)

	mgr, err := natsx.NewManager(t.Context(), []config.NATS{{
		Name: "local", URL: ns.ClientURL(), User: "admin", Password: "admin",
		TapAccounts: []config.TapAccount{{Name: "apps", User: "app", Password: "app"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	cfg.MaxRate, cfg.MaxDuration, cfg.MaxTaps = 1000, 1500*time.Millisecond, 4
	cfg.Chains = func(string) (codec.Chain, error) { return codec.DefaultFallbacks(), nil }
	srv := httptest.NewServer(Mux(mgr, nil, Options{API: true, Tap: &cfg}, slog.New(slog.DiscardHandler), nil))
	t.Cleanup(srv.Close)
	pub, err := nats.Connect(ns.ClientURL(), nats.UserInfo("app", "app"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pub.Close)
	return &tapFixture{srv: srv, pub: pub}
}

// tapConfig reads /api/tap/config.
func (f *tapFixture) tapConfig(ctx context.Context, t *testing.T) tapConfigBody {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.srv.URL+"/api/tap/config", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var body tapConfigBody
	err = json.NewDecoder(resp.Body).Decode(&body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// count runs one tap to its MaxDuration and returns the messages it got.
func (f *tapFixture) count(ctx context.Context, t *testing.T, query url.Values) int {
	t.Helper()
	events, status := f.openQuery(ctx, t, query)
	if status != http.StatusOK {
		t.Fatalf("%v: status = %d", query, status)
	}
	n := 0
	for ev := range events {
		if ev.name == "message" {
			n++
		}
	}
	return n
}

func TestTapAccounts(t *testing.T) {
	f := newAccountsFixture(t, Tap{})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	body := f.tapConfig(ctx, t)
	if body.CustomLogin {
		t.Error("custom_login is on by default")
	}
	if len(body.Clusters) != 1 || body.Clusters[0].LoginAccount != "SYS" || !slices.Equal(body.Clusters[0].Accounts, []string{"apps"}) {
		t.Fatalf("clusters = %+v, want local with login account SYS and tap account apps", body.Clusters)
	}

	if _, status := f.openQuery(ctx, t, url.Values{"subject": {"demo.a"}, "account": {"nope"}}); status != http.StatusBadRequest {
		t.Errorf("unknown account: status = %d, want 400", status)
	}

	f.header = http.Header{TapUserHeader: {"app"}, TapPasswordHeader: {"app"}}
	if _, status := f.openQuery(ctx, t, url.Values{"subject": {"demo.a"}}); status != http.StatusForbidden {
		t.Errorf("custom login while off: status = %d, want 403", status)
	}
	f.header = nil

	stop := make(chan struct{})
	defer close(stop)
	go publishUntil(f.pub, stop, "demo.a", []byte(`{"n":1}`))

	if n := f.count(ctx, t, url.Values{"subject": {"demo.a"}}); n != 0 {
		t.Errorf("the system-account login saw %d application messages, want 0", n)
	}
	if n := f.count(ctx, t, url.Values{"subject": {"demo.a"}, "account": {"apps"}}); n == 0 {
		t.Error("the apps tap account saw no message")
	}
}

func TestTapCustomLogin(t *testing.T) {
	f := newAccountsFixture(t, Tap{CustomLogin: true})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	if !f.tapConfig(ctx, t).CustomLogin {
		t.Error("custom_login = false, want true")
	}
	for _, tc := range []struct {
		name   string
		header http.Header
		query  url.Values
		want   int
	}{
		{"wrong password", http.Header{TapUserHeader: {"app"}, TapPasswordHeader: {"nope"}}, nil, http.StatusForbidden},
		{"no password", http.Header{TapUserHeader: {"app"}}, nil, http.StatusBadRequest},
		{"with an account", http.Header{TapUserHeader: {"app"}, TapPasswordHeader: {"app"}}, url.Values{"account": {"apps"}}, http.StatusBadRequest},
	} {
		f.header = tc.header
		q := url.Values{"subject": {"demo.a"}}
		maps.Copy(q, tc.query)
		if _, status := f.openQuery(ctx, t, q); status != tc.want {
			t.Errorf("%s: status = %d, want %d", tc.name, status, tc.want)
		}
	}

	stop := make(chan struct{})
	defer close(stop)
	go publishUntil(f.pub, stop, "demo.a", []byte(`{"n":1}`))

	f.header = http.Header{TapUserHeader: {"app"}, TapPasswordHeader: {"app"}}
	if n := f.count(ctx, t, url.Values{"subject": {"demo.a"}}); n == 0 {
		t.Error("the custom login saw no message")
	}
}
