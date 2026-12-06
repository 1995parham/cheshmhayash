package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/auth"
	"github.com/1995parham/cheshmhayash/internal/codec"
	"github.com/1995parham/cheshmhayash/internal/metrics"
	"github.com/1995parham/cheshmhayash/internal/natsx"
	"github.com/1995parham/cheshmhayash/internal/schema"
)

// Tap is the configuration of the live tap. A nil *Tap in Options leaves
// the tap routes unregistered.
type Tap struct {
	// Allow lists the subject patterns a tap may subscribe to; empty
	// allows any subject.
	Allow []string
	// MaxRate is the most messages per second sent to one browser.
	MaxRate int
	// MaxDuration closes a tap after this long.
	MaxDuration time.Duration
	// MaxTaps is the most taps this process serves at a time.
	MaxTaps int
	// ReadOnlyAllowed lets readonly users tap when auth is on; otherwise
	// only admins may.
	ReadOnlyAllowed bool
	// Chains builds the decoder chain for one tap; force is the protobuf
	// type for every payload, or "". It fails when force names a type the
	// schema registry does not hold.
	Chains func(force string) (codec.Chain, error)
	// Schemas describes the loaded protobuf schemas for the dashboard, so
	// people know which type decoded a message and where to read it.
	Schemas TapSchemas
	// CustomLogin accepts a NATS user and password from the request
	// headers TapUserHeader and TapPasswordHeader, for that tap only.
	CustomLogin bool
}

// The request headers of a custom tap login. They are headers, not query
// parameters, so access logs do not record the password.
const (
	TapUserHeader     = "X-Tap-User"
	TapPasswordHeader = "X-Tap-Password"
)

// TapSchemas is the schema state the tap page shows.
type TapSchemas struct {
	// TypeHeader is the message header that names a payload's type, or ""
	// when header lookup is off.
	TypeHeader string            `json:"type_header"`
	Sources    []TapSchemaSource `json:"sources"`
	Subjects   []TapSubjectRule  `json:"subjects"`
}

// TapSchemaSource is one schema source: the prefix of its message
// references and where its .proto files live.
type TapSchemaSource struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Path       string `json:"path"`
	Repository string `json:"repository,omitempty"`
	Messages   int    `json:"messages"`
	Skipped    int    `json:"skipped,omitempty"`
}

// TapSubjectRule maps the subjects that match a pattern to a message type.
type TapSubjectRule struct {
	Match   string `json:"match"`
	Message string `json:"message"`
}

const (
	tapBuffer        = 4096
	tapStatsInterval = 2 * time.Second
	tapHeartbeat     = 15 * time.Second
)

type tapHandler struct {
	mgr     *natsx.Manager
	cfg     *Tap
	log     *slog.Logger
	metrics *metrics.Metrics
	open    atomic.Int64
}

func (t *tapHandler) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tap/config", t.config)
	mux.HandleFunc("GET /api/tap/clusters/{cluster}/stream", t.stream)
}

type tapConfigBody struct {
	Allow              []string          `json:"allow"`
	MaxRate            int               `json:"max_rate"`
	MaxDurationSeconds int               `json:"max_duration_seconds"`
	CanTap             bool              `json:"can_tap"`
	CustomLogin        bool              `json:"custom_login"`
	Schemas            TapSchemas        `json:"schemas"`
	Clusters           []tapClusterLogin `json:"clusters"`
}

// tapClusterLogin says which accounts a tap on one cluster can subscribe
// in: the account of the cluster's own login, and the tap accounts.
type tapClusterLogin struct {
	Name string `json:"name"`
	// LoginAccount is the account of the cluster's own login, or "" when
	// the server did not say.
	LoginAccount string   `json:"login_account"`
	Accounts     []string `json:"accounts"`
}

func (t *tapHandler) config(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	names := t.mgr.Names()
	clusters := make([]tapClusterLogin, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		c := t.mgr.Get(name)
		clusters[i] = tapClusterLogin{Name: name, Accounts: c.TapAccounts()}
		wg.Go(func() { clusters[i].LoginAccount = c.LoginAccount(ctx) })
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, tapConfigBody{
		Allow:              append([]string{}, t.cfg.Allow...),
		MaxRate:            t.cfg.MaxRate,
		MaxDurationSeconds: int(t.cfg.MaxDuration.Seconds()),
		CanTap:             t.permitted(r) == nil,
		CustomLogin:        t.cfg.CustomLogin,
		Schemas:            t.cfg.Schemas,
		Clusters:           clusters,
	})
}

// permitted applies the role rule. With auth off there is no identity and
// the dashboard is open, so the tap is too.
func (t *tapHandler) permitted(r *http.Request) error {
	id, ok := auth.FromContext(r.Context())
	if !ok {
		return nil
	}
	if id.Role == auth.RoleAdmin || t.cfg.ReadOnlyAllowed {
		return nil
	}
	return errors.New("the tap needs the admin role")
}

func (t *tapHandler) allowed(subject string) bool {
	return len(t.cfg.Allow) == 0 || slices.ContainsFunc(t.cfg.Allow, func(a string) bool {
		return schema.PatternCovers(a, subject)
	})
}

// tapEvent is one message sent to the browser.
type tapEvent struct {
	Seq     int64           `json:"seq"`
	Time    time.Time       `json:"time"`
	Subject string          `json:"subject"`
	Reply   string          `json:"reply,omitempty"`
	Size    int             `json:"size"`
	Headers codec.Header    `json:"headers,omitempty"`
	Format  codec.Format    `json:"format"`
	Type    string          `json:"type,omitempty"`
	Notes   []string        `json:"notes,omitempty"`
	Payload json.RawMessage `json:"payload"`
}

type tapStats struct {
	Received int64 `json:"received"`
	Sent     int64 `json:"sent"`
	Skipped  int64 `json:"skipped"`
	Dropped  int64 `json:"dropped"`
}

func (t *tapHandler) stream(w http.ResponseWriter, r *http.Request) {
	if err := t.permitted(r); err != nil {
		writeJSON(w, http.StatusForbidden, apiError{Message: err.Error()})
		return
	}
	subject := r.URL.Query().Get("subject")
	if err := schema.ValidatePattern(subject); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Message: fmt.Sprintf("subject %q: %v", subject, err)})
		return
	}
	if !t.allowed(subject) {
		writeJSON(w, http.StatusForbidden, apiError{Message: fmt.Sprintf("subject %q is not in the tap allow list", subject)})
		return
	}
	chain, err := t.cfg.Chains(r.URL.Query().Get("type"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Message: fmt.Sprintf("type: %v", err)})
		return
	}
	c := t.mgr.Get(r.PathValue("cluster"))
	if c == nil {
		writeJSON(w, http.StatusNotFound, apiError{Message: "unknown cluster"})
		return
	}
	account := r.URL.Query().Get("account")
	login := tapLogin{user: r.Header.Get(TapUserHeader), password: r.Header.Get(TapPasswordHeader)}
	if err := t.checkLogin(login, account); err != nil {
		writeJSON(w, err.status, apiError{Message: err.msg})
		return
	}
	if n := t.open.Add(1); n > int64(t.cfg.MaxTaps) {
		t.open.Add(-1)
		writeJSON(w, http.StatusTooManyRequests, apiError{Message: "too many taps are open; close one and retry"})
		return
	}
	defer t.open.Add(-1)
	defer t.metrics.TapOpened()()

	conn, err := t.conn(c, login, account)
	if err != nil {
		t.connError(w, err)
		return
	}
	if login.set() {
		defer conn.Close()
	}

	msgs := make(chan *nats.Msg, tapBuffer)
	sub, err := conn.ChanSubscribe(subject, msgs)
	if err != nil {
		upstreamError(w, t.log, err)
		return
	}
	defer func() { _ = sub.Unsubscribe() }()

	who := "anonymous"
	if id, ok := auth.FromContext(r.Context()); ok {
		who = id.Email
	}
	t.log.Info("tap opened", "who", who, "cluster", c.Name(), "account", account, "login", login.user, "subject", subject)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	// A writer that cannot flush cannot stream; end the response.
	if err := rc.Flush(); err != nil {
		t.log.Warn("tap cannot stream", "err", err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), t.cfg.MaxDuration)
	defer cancel()

	var st tapStats
	reason := t.pump(ctx, w, rc, msgs, sub, chain, &st)
	t.log.Info("tap closed", "who", who, "cluster", c.Name(), "account", account, "login", login.user, "subject", subject, "reason", reason,
		"received", st.Received, "sent", st.Sent, "skipped", st.Skipped, "dropped", st.Dropped)
}

// tapLogin is a NATS login typed in the Tap tab; empty when none was.
type tapLogin struct{ user, password string }

func (l tapLogin) set() bool { return l.user != "" || l.password != "" }

type tapRefusal struct {
	status int
	msg    string
}

// checkLogin refuses a custom login the settings do not allow, or one
// that comes with a tap account too.
func (t *tapHandler) checkLogin(login tapLogin, account string) *tapRefusal {
	switch {
	case !login.set():
		return nil
	case !t.cfg.CustomLogin:
		return &tapRefusal{http.StatusForbidden, "custom tap logins are off; set [tap] custom_login = true"}
	case account != "":
		return &tapRefusal{http.StatusBadRequest, "use a tap account or a custom login, not both"}
	case login.user == "" || login.password == "":
		return &tapRefusal{http.StatusBadRequest, "a custom login needs a user and a password"}
	}
	return nil
}

// conn returns the connection a tap subscribes with: a new one for a
// custom login, else the tap account's or the cluster's own.
func (t *tapHandler) conn(c *natsx.Cluster, login tapLogin, account string) (*nats.Conn, error) {
	if login.set() {
		return c.DialTap(login.user, login.password)
	}
	return c.TapConn(account)
}

// connError answers a tap whose connection failed. A refused login is the
// person's mistake, so it is a 403 with the server's reason, not a 502.
func (t *tapHandler) connError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, natsx.ErrUnknownTapAccount):
		writeJSON(w, http.StatusBadRequest, apiError{Message: err.Error()})
	case errors.Is(err, nats.ErrAuthorization):
		writeJSON(w, http.StatusForbidden, apiError{Message: "NATS refused the login: " + err.Error()})
	default:
		upstreamError(w, t.log, err)
	}
}

// pump sends messages until the tap ends and returns why it ended.
func (t *tapHandler) pump(
	ctx context.Context,
	w http.ResponseWriter,
	rc *http.ResponseController,
	msgs <-chan *nats.Msg,
	sub *nats.Subscription,
	chain codec.Chain,
	st *tapStats,
) string {
	stats := time.NewTicker(tapStatsInterval)
	defer stats.Stop()
	hb := time.NewTicker(tapHeartbeat)
	defer hb.Stop()

	window := time.Now()
	inWindow := 0
	send := func(event string, v any) bool {
		b, err := json.Marshal(v)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}

	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) && send("end", map[string]string{"reason": "max_duration"}) {
				return "max_duration"
			}
			return "client"
		case <-hb.C:
			if _, err := w.Write([]byte(": heartbeat\n\n")); err != nil {
				return "client"
			}
			if err := rc.Flush(); err != nil {
				return "client"
			}
		case <-stats.C:
			if n, err := sub.Dropped(); err == nil {
				st.Dropped = int64(n)
			}
			if !send("stats", st) {
				return "client"
			}
		case m := <-msgs:
			st.Received++
			if now := time.Now(); now.Sub(window) >= time.Second {
				window, inWindow = now, 0
			}
			if inWindow >= t.cfg.MaxRate {
				st.Skipped++
				continue
			}
			inWindow++
			msg := codec.Message{Subject: m.Subject, Header: codec.Header(m.Header), Data: m.Data}
			d := chain.Decode(msg)
			st.Sent++
			if !send("message", tapEvent{
				Seq: st.Received, Time: time.Now(), Subject: m.Subject, Reply: m.Reply, Size: len(m.Data),
				Headers: msg.Header, Format: d.Format, Type: d.Type, Notes: d.Notes, Payload: d.Body,
			}) {
				return "client"
			}
		}
	}
}
