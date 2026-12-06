package natsx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/config"
)

// ErrUnknownTapAccount is returned for a tap account the cluster does not
// configure.
var ErrUnknownTapAccount = errors.New("unknown tap account")

// accountInfoTimeout bounds the $SYS.REQ.USER.INFO request that names a
// login's account.
const accountInfoTimeout = time.Second

// tapLogins are a cluster's extra logins for the live tap. A connection
// is dialled on the first tap that uses it and kept for the next ones.
type tapLogins struct {
	cfgs  []config.TapAccount
	mu    sync.Mutex
	conns map[string]*nats.Conn
	// account is the account of the cluster's own login, once known.
	account string
}

func newTapLogins(cfgs []config.TapAccount) tapLogins {
	return tapLogins{cfgs: cfgs, conns: make(map[string]*nats.Conn, len(cfgs))}
}

func (t *tapLogins) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for name, nc := range t.conns {
		_ = nc.Drain()
		delete(t.conns, name)
	}
}

// TapAccounts lists the names of the cluster's tap accounts, in the
// configured order.
func (c *Cluster) TapAccounts() []string {
	out := make([]string, 0, len(c.tap.cfgs))
	for _, a := range c.tap.cfgs {
		out = append(out, a.Name)
	}
	return out
}

// TapConn returns the connection a tap subscribes with: the cluster's own
// for account "", else the named tap account's, dialled on first use.
func (c *Cluster) TapConn(account string) (*nats.Conn, error) {
	if account == "" {
		return c.nc, nil
	}
	var cfg *config.TapAccount
	for i := range c.tap.cfgs {
		if c.tap.cfgs[i].Name == account {
			cfg = &c.tap.cfgs[i]
			break
		}
	}
	if cfg == nil {
		return nil, fmt.Errorf("%w %q on cluster %s", ErrUnknownTapAccount, account, c.name)
	}

	c.tap.mu.Lock()
	defer c.tap.mu.Unlock()
	if nc := c.tap.conns[account]; nc != nil && !nc.IsClosed() {
		return nc, nil
	}
	nc, err := nats.Connect(c.url, dialOptions("cheshmhayash/"+c.name+"/tap/"+account, c.name,
		c.requestTimeout, cfg.CredsFile, cfg.User, cfg.Password)...)
	if err != nil {
		return nil, fmt.Errorf("connect tap account %q of %s: %w", account, c.name, err)
	}
	c.tap.conns[account] = nc
	return nc, nil
}

// DialTap connects with a login a person typed, for one tap. It never
// reconnects, and the caller closes it when the tap ends.
func (c *Cluster) DialTap(user, password string) (*nats.Conn, error) {
	opts := append(dialOptions("cheshmhayash/"+c.name+"/tap/login/"+user, c.name,
		c.requestTimeout, "", user, password), nats.NoReconnect())
	nc, err := nats.Connect(c.url, opts...)
	if err != nil {
		return nil, fmt.Errorf("connect to %s as %q: %w", c.name, user, err)
	}
	return nc, nil
}

// LoginAccount names the account the cluster's own login is in, asked once
// with $SYS.REQ.USER.INFO and then remembered. It is "" when the server
// does not answer, and is asked again next time.
func (c *Cluster) LoginAccount(ctx context.Context) string {
	c.tap.mu.Lock()
	known := c.tap.account
	c.tap.mu.Unlock()
	if known != "" {
		return known
	}
	ctx, cancel := context.WithTimeout(ctx, accountInfoTimeout)
	defer cancel()
	msg, err := c.nc.RequestWithContext(ctx, "$SYS.REQ.USER.INFO", nil)
	if err != nil {
		return ""
	}
	var reply struct {
		Data struct {
			Account     string `json:"account"`
			AccountName string `json:"account_name"`
		} `json:"data"`
	}
	if json.Unmarshal(msg.Data, &reply) != nil {
		return ""
	}
	name := reply.Data.AccountName
	if name == "" {
		name = reply.Data.Account
	}
	c.tap.mu.Lock()
	c.tap.account = name
	c.tap.mu.Unlock()
	return name
}
