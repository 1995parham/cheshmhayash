// Package natsctx dials NATS from the contexts the official `nats` CLI
// stores (~/.config/nats/context/<name>.json, or under $XDG_CONFIG_HOME).
//
// Loading and the connection options come from jsm.go's natscontext package,
// the same code natscli runs, so every field natscli honours works here too:
// user/password, token, creds, nkey (a seed file path), user_jwt + user_seed,
// tls_cert/tls_key/ca, socks_proxy, inbox_prefix, and the JetStream API
// prefix or domain (through Conn.Manager and APIPrefix).
package natsctx

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/jsm.go/natscontext"
	"github.com/nats-io/nats.go"
)

// defaultJSAPIPrefix is the JetStream API prefix when a context sets neither
// jetstream_api_prefix nor jetstream_domain.
const defaultJSAPIPrefix = "$JS.API"

// Conn wraps a *nats.Conn with the context name it came from, so callers can
// pass it to other packages without re-threading the context name everywhere.
type Conn struct {
	*nats.Conn

	Name string

	jsmOpts []jsm.Option
}

// Manager returns a JetStream manager on the connection that uses the
// context's JetStream API prefix, event prefix and domain. Code that talks
// JetStream through jsm must use it instead of jsm.New(c.Conn), or a context
// with a JetStream domain or a custom API prefix asks the wrong subjects.
func (c *Conn) Manager(opts ...jsm.Option) (*jsm.Manager, error) {
	mgr, err := jsm.New(c.Conn, append(slices.Clone(c.jsmOpts), opts...)...)
	if err != nil {
		return nil, fmt.Errorf("jsm.New(%s): %w", c.Name, err)
	}

	return mgr, nil
}

// validateName refuses names that aren't a single, local path component so a
// name reaching us from chat (e.g. `/cheshmhayash cluster <ctx>`) can't
// escape the context directory with separators or ".." (e.g.
// "../../etc/passwd"). natscontext.ValidateName checks the same, but this
// check does not depend on a library's rule staying as strict.
func validateName(name string) error {
	if name == "" || strings.ContainsAny(name, `/\`) || !filepath.IsLocal(name) {
		return fmt.Errorf("invalid nats context name %q", name)
	}

	if err := natscontext.ValidateName(name); err != nil {
		return fmt.Errorf("invalid nats context name %q: %w", name, err)
	}

	return nil
}

// load reads the named context from the natscli store.
func load(name string) (*natscontext.Context, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}

	nctx, err := natscontext.New(name, true)
	if err != nil {
		return nil, fmt.Errorf("load nats context %s: %w", name, err)
	}

	return nctx, nil
}

// dial connects with the context's options plus extra, bounding the dial by
// ctx: a cancelled ctx fails at once, and a deadline that comes before
// timeout shortens the dial timeout.
func dial(ctx context.Context, nctx *natscontext.Context, timeout time.Duration, extra ...nats.Option) (*nats.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
	}

	opts, err := nctx.NATSOptions(append(extra, nats.Timeout(timeout))...)
	if err != nil {
		return nil, fmt.Errorf("nats context %s: %w", nctx.Name, err)
	}

	nc, err := nats.Connect(nctx.ServerURL(), opts...)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", nctx.ServerURL(), err)
	}

	return nc, nil
}

// Connect dials the cluster the named natscli context describes.
func Connect(ctx context.Context, name string) (*Conn, error) {
	nctx, err := load(name)
	if err != nil {
		return nil, err
	}

	jsmOpts, err := nctx.JSMOptions()
	if err != nil {
		return nil, fmt.Errorf("nats context %s: %w", name, err)
	}

	nc, err := dial(ctx, nctx, nats.GetDefaultOptions().Timeout, nats.Name("cheshmhayash"))
	if err != nil {
		return nil, err
	}

	return &Conn{Conn: nc, Name: name, jsmOpts: jsmOpts}, nil
}

// APIPrefix returns the JetStream API subject prefix of the named context:
// jetstream_api_prefix when set, else the prefix of jetstream_domain, else
// "$JS.API". Code that builds raw `$JS.API.*` subjects uses it.
func APIPrefix(name string) (string, error) {
	nctx, err := load(name)
	if err != nil {
		return "", err
	}

	switch {
	case nctx.JSAPIPrefix() != "":
		return nctx.JSAPIPrefix(), nil
	case nctx.JSDomain() != "":
		return "$JS." + nctx.JSDomain() + ".API", nil
	default:
		return defaultJSAPIPrefix, nil
	}
}

// Info is a metadata snapshot of one context file: enough to render a
// clusters table without dialing. The password and other secrets are *not*
// included on purpose — this is the chat-readable view.
type Info struct {
	Name string
	URL  string
	User string
}

// List enumerates every natscli context the process can see, sorted by
// name. It returns an empty slice when there are none (e.g. a CLI invocation
// with no contexts installed) rather than an error. A context that fails to
// load is left out.
func List() ([]Info, error) {
	names := natscontext.KnownContexts()
	out := make([]Info, 0, len(names))

	for _, name := range names {
		nctx, err := load(name)
		if err != nil {
			continue
		}

		out = append(out, Info{Name: name, URL: nctx.ServerURL(), User: nctx.User()})
	}

	slices.SortFunc(out, func(a, b Info) int { return strings.Compare(a.Name, b.Name) })

	return out, nil
}

// probeTimeout caps how long Probe will wait. Short on purpose — chat
// commands feel slow past ~5 s and the bot may probe several contexts
// in parallel.
const probeTimeout = 3 * time.Second

// Probe opens a short-lived connection to the named context and
// immediately closes it. Used by the `clusters` chat command to render a
// reachable Y/N column without keeping a long-lived connection open.
func Probe(ctx context.Context, name string) error {
	nctx, err := load(name)
	if err != nil {
		return err
	}

	nc, err := dial(ctx, nctx, probeTimeout, nats.Name("cheshmhayash-probe"), nats.NoReconnect())
	if err != nil {
		return err
	}

	nc.Close()

	return nil
}
