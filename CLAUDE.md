# CLAUDE.md

Project notes for Claude / Claude Code. Keep this short and current;
prefer deleting stale lines over qualifying them.

## What this is

`cheshmhayash` is a NATS administration dashboard. The backend speaks
NATS on `$SYS.REQ.*` and `$JS.API.*` — the same channels `natscli` uses
— and exposes the results as plain HTTP + JSON. The frontend is a React
panel that talks to that JSON API. One binary holds every component as
a subcommand: `serve` (API + SPA + notifier, selected by `--components`)
and `mcp` (the **MCP server** over stdio or HTTP for LLM tool-use). The
**webhook notifier** fans JetStream advisory events out to Slack/Mattermost/
Matrix. There is **no** HTTP monitoring port (`:8222`) requirement; only
the NATS client port (`:4222`).

## Layout

```
.
├── cmd/cheshmhayash/               # thin main → internal/cmd.Execute()
├── internal/
│   ├── cmd/                       # urfave/cli v3 tree: root.go, serve/, mcp/, sub/, pub/, schemacmd/,
│   │                              #   consumer/, peer/, stream/, bot/ (the former natsie)
│   ├── ops/                       # operations code: scanner, cleanup, protect, manifest, chatops,
│   │                              #   owners, audit, approval (signed URLs),
│   │                              #   infra/{config,natsctx,httpsrv,notify,store,…}
│   ├── cliutil/                   # shared flags: --config, cluster/server, --schemas
│   ├── httpserver/                # http.Server + graceful shutdown (serve, mcp)
│   ├── health/                    # JetStream findings over a JSZ overview (reuses ops/scanner rules)
│   ├── history/                   # bounded per-cluster 15m overview history (trends) from cache refreshes
│   ├── schema/                    # protobuf registry: descriptor_set / proto_dir sources + subject router
│   ├── codec/                     # decoder chain (protobuf → json → text → protowire → base64) + Encode
│   ├── render/                    # pretty / json-lines / raw message printer
│   ├── config/                    # koanf loader: struct defaults → settings.toml → env
│   ├── natsx/                     # NATS client + admin/jsm subjects + overview cache
│   ├── metrics/                   # serve's Prometheus metrics (/metrics)
│   ├── handler/                   # http.ServeMux routes (Go 1.22+ pattern syntax)
│   ├── auth/                      # OIDC + HMAC-signed cookie sessions + MCP bearer
│   ├── mcp/                       # MCP server on the official go-sdk: stdio + Streamable HTTP
│   └── notify/                    # JS advisory → slack/mattermost/matrix webhooks
├── frontend/                      # React 19 + TS 7 + Vite 8 SPA
│   ├── src/
│   │   ├── App.tsx                # shell + tabs + hero
│   │   ├── api.ts                 # typed fetch client + overview aggregator
│   │   ├── hooks/useOverviewStream.ts  # EventSource → overview snapshots (poll fallback)
│   │   ├── hooks/usePoll.ts       # abortable interval load, paused while the page is hidden
│   │   ├── components/            # ServersView / JetStreamView / TopologyView / …
│   │   └── state/                 # toast + confirm contexts
│   ├── public/banner.png          # served as /banner.png (also the hero bg)
│   └── dist/                      # build output — served by Go in prod
├── settings.toml                  # operator override (gitignored)
├── Dockerfile                     # multi-stage: node → go → distroless:nonroot
├── chart/cheshmhayash-chart/      # Helm chart → ghcr.io/1995parham/cheshmhayash-chart on tags
├── docs/screenshots/              # README hero strip
└── .github/workflows/             # ci.yaml (lint+test+vuln+e2e+helm) + release.yaml (image+grype+chart+cosign)
```

## Build & run

Local dev — the Vite dev server proxies `/api` + `/healthz` to the Go
process on `:1378`:

```sh
go run ./cmd/cheshmhayash serve       # backend on :1378
cd frontend && npm run dev            # UI on :5173 with HMR
```

Production (`serve` runs API + built SPA from `frontend/dist` + notifier):

```sh
cd frontend && npm run build
go build -o ./bin/cheshmhayash ./cmd/cheshmhayash
./bin/cheshmhayash serve                            # http://127.0.0.1:1378
./bin/cheshmhayash serve --components api,notify    # pick parts: api, ui, notify
```

`--components` (env `CHESHMHAYASH_COMPONENTS`) is validated at start; an
unknown name is fatal. `/healthz`, `/readyz` and `/metrics` are always
served (outside `/api/`, so public with auth on; logged at Debug). Without `api`, `/api/*`
answers 404 instead of the SPA fallback. The chart passes `components`.

Docker — `docker build -t cheshmhayash .` and `docker run -p 1378:1378
-v "$PWD/settings.toml:/app/settings.toml:ro" cheshmhayash`. The image
ships one binary; ENTRYPOINT is `/app/cheshmhayash`, CMD is `serve`. Run
the MCP server with `docker run … cheshmhayash mcp --http`.

MCP server — the `mcp` subcommand. The dashboard does not serve `/mcp`:

```sh
./bin/cheshmhayash mcp                       # stdio, read-only tool set
./bin/cheshmhayash mcp --write               # + purge/delete/kick/reload/stepdown (env CHESHMHAYASH_MCP_WRITE=1)
./bin/cheshmhayash mcp --http                # Streamable HTTP /mcp on server.host:port
./bin/cheshmhayash mcp --http --addr :8080   # …or an explicit listen address
```

It reuses `settings.toml`; logs always go to stderr because stdout is the
JSON-RPC channel in stdio mode. In `--http` mode it serves `/mcp`,
`/healthz`, and the RFC 9728 OAuth metadata, gated by the `auth.mcp_*`
config. `/mcp` keeps `Mcp-Session-Id` sessions in memory (30 min idle
timeout); `--stateless` (`CHESHMHAYASH_MCP_STATELESS`) drops them for
replicas without sticky sessions. A request with an `Origin` not on
`--allowed-origin` (`CHESHMHAYASH_MCP_ALLOWED_ORIGINS`) is a 403; no
`Origin` passes.

Client commands — `sub`, `pub`, `schema` (see docs/manual.md "Protobuf-aware
pub/sub"). They load settings quietly with `config.AllowNoClusters()` so
`--server` works without a settings file, write to `cmd.Root().Writer`
(tests capture it), and share flags via `internal/cliutil`. A new schema
source type is one entry in `schema.Loaders`; a new payload format is one
`codec.Decoder` in the chain. `internal/cmd/cmd_test.go` runs them
end-to-end against an embedded nats-server.

Browser E2E — `go test -tags e2e ./test/e2e` boots an embedded NATS with
a deterministic, time-varying workload (growing backlogs, late acks,
resource churn, one recreated consumer), the real serve pipeline and the
built SPA, then runs the Playwright suite in `frontend/e2e/` against it
(system Chrome, no download). The specs live next to
`playwright.config.ts`. CI runs it in the `e2e` job and uploads the
HTML report and traces when it fails.

Live tap — `[tap]` (off by default) registers `GET /api/tap/config` and
`GET /api/tap/clusters/{c}/stream?subject=&type=&account=` (SSE: `message`,
`stats`, `end`) in `internal/handler/tap.go`. It is bounded by `allow`
(`schema.PatternCovers`), `max_rate`, `max_duration_seconds`, `max_taps`
and `role` (admin by default when auth is on), logs every tap, and decodes
with the same chain as `sub`; a `type` no schema source defines is a 400.
`/api/tap/config` also returns the loaded schema sources (with their
optional `repository` URL), the subject rules and the type header, which
`TapView` shows so people know where a message definition lives, and per
cluster the account of its own login (`$SYS.REQ.USER.INFO`, cached) and
its `[[nats.tap_accounts]]`. A subscription sees only its login's account,
and the cluster login is usually `$SYS`, so `?account=` subscribes with a
tap account's login instead (`natsx.Cluster.TapConn`, dialled lazily and
kept; an unknown name is a 400). With `[tap].custom_login` (off by
default) a tap may instead carry a typed login in the `X-Tap-User` /
`X-Tap-Password` headers (never the query: access logs): the handler
dials it for that tap only (`natsx.Cluster.DialTap`, no reconnect,
closed at the end); a refused login is a 403. The SPA's
`TapView` reads the stream with `fetch` (not EventSource) so refusals show
their reason and nothing reconnects.

Health — `internal/health.Analyze` folds the cached JSZ overview (each
stream and consumer from its own leader's reply; only the leader knows
every replica's state) and runs the `ops/scanner` rules on it
(`ClassifyConsumer`, `IsUnlimited`, `AggregatePeers`, `PlacementSkew`) plus
ack-pending-full, near-limit and Raft checks. It is pure (no I/O); the
`/health` route, the MCP tool `jetstream_health` and the SPA's `HealthView`
use it. A new rule goes there, not in the frontend. The SPA keeps the
active tab in the URL hash (`#health`).

Operations commands — `consumer scan|apply|owner`, `peer check`, `stream
report`, `bot serve` (docs/operations.md). They came from natsie (history
under `natsie/` before the move, then `git log --follow`). They connect
through natscli contexts (`$XDG_CONFIG_HOME/nats/context/*.json`, loaded by
jsm.go's `natscontext` in `ops/infra/natsctx`; use `Conn.Manager()`, not
`jsm.New`, so a JetStream domain or API prefix is honoured) and read their own
YAML file via the global `--ops-config` (`CHESHMHAYASH_OPS_CONFIG`; default
`~/.config/cheshmhayash/ops.yaml`, falls back to `~/.config/natsie/
config.yaml`; env overrides `CHESHMHAYASH_OPS_<SECTION>__<KEY>`). Invariants:

- **Auto-delete is opt-in.** Default is scan → hand-edited manifest →
  apply; `--delete` / a schedule's `auto_delete: true` turn it on.
- **Every deletion goes through `ops/cleanup.Apply`**, which re-verifies
  each consumer against live state and applies the `ops/protect` veto
  (consumers owned by NACK, Terraform or GitOps). Never add a deletion path
  around it. Deletes use raw `$JS.API.CONSUMER.DELETE` (leading-dash names);
  `Options.APIPrefix` swaps `$JS.API` for the context's domain or prefix.
  A nil `*protect.Protector` applies the default rules, never none. The
  dashboard's consumer `DELETE` and the MCP `consumer_delete` are single
  deletes outside `Apply`; they still check `protect.InfoReason` (default
  rules) and refuse with 409 / a tool error, with no override.
- **The bot logs with `log/slog`** like the rest of the repo; only
  `ops/infra/httpsrv` still takes a `*log.Logger`, fed by `slog.NewLogLogger`.
  The scheduler gives every run a context that `Stop` cancels, skips a tick
  while the previous run of that job is still going, and reads specs in
  `bot.timezone` (UTC when empty).
- **`bot serve` is single-writer** (scheduler, file store, audit log): the
  chart's `bot.*` workload is one replica with `Recreate`. Its HTTP
  listener uses echo v5. `signing_key` is the HMAC key of the signed
  `/approve` and `/manifest` URLs; `ops/approval` is the only token code
  (bound to purpose, ID, manifest digest and expiry `approval_ttl`, 24h).
  An approve URL is single-use through the store's applied marker (410
  after use). `slash_token` gates `/slash`; empty falls back to
  `signing_key` with a WARN, for old deployments.

Docs site and demo — `site/` is an Astro Starlight site published to
GitHub Pages (`https://1995parham.me/cheshmhayash/`) by
`.github/workflows/pages.yaml`. The workflow also builds the SPA with
`npm run build:demo` (`vite --mode demo`, output `frontend/dist-demo`) and
serves it at `/demo/`. Demo mode imports `src/demo/shim.ts`, which answers
`/api/*` from the recorded snapshot in `frontend/demo/data` (one JSON file
per API path; `health@<min_idle>.json` for health), refuses writes, moves
the overview numbers and plays a synthetic tap. **The snapshot must hold no
real names, IPs or server IDs:** rename everything before it is committed.

## Configuration

Settings load in order:

1. Go struct defaults (`internal/config/default.go`)
2. `settings.toml` (optional, gitignored)
3. `CHESHMHAYASH__*` env vars

Env keys use `__` for nesting; list elements are indexed
(`CHESHMHAYASH__NATS__0__USER=admin`). The env layer is overlaid
manually after koanf Unmarshal so `[]NATS` slices merge per-index
instead of getting clobbered by koanf's numeric-keyed-map merge.

```toml
[server]
host = "127.0.0.1"
port = 1378

[[nats]]
name = "local"
url = "nats://127.0.0.1:4222"
user = "admin"
password = "•••"
request_timeout_ms   = 5000
discovery_timeout_ms = 1500

# Optional — more logins for the live tap, one per application account
# [[nats.tap_accounts]]
# name = "apps"
# user = "tap"
# password = "•••"

# Optional — chat webhooks (Slack/Mattermost/Matrix-via-hookshot)
# [[notify]]
# provider = "slack"
# url = "https://hooks.slack.com/services/…"
# channel = "#nats-events"

# Optional — OIDC dashboard auth + MCP bearer keys (see settings.toml
# for the full template). Off by default; turning [auth].enabled = true
# requires oidc.issuer/client_id/redirect_url, a session.secret (≥16 chars),
# and at least one entry under access.allowed_{emails,domains,groups}.
# Optionally set [auth.access.admin].allowed_{emails,domains,groups} to
# split write access from read-only — everyone who signs in but isn't on
# the admin list is read-only.
```

Env knobs:

- `CHESHMHAYASH_MCP_WRITE=1` — `mcp --write`: register destructive MCP tools
- `CHESHMHAYASH_MCP_STATELESS=1` — `mcp --stateless`: no MCP sessions on `/mcp`
- `CHESHMHAYASH_MCP_ALLOWED_ORIGINS=a,b` — `mcp --allowed-origin`: browser origins `/mcp` accepts
- `CHESHMHAYASH_MCP_SAMPLE=1` — `mcp --allow-sampling`: register `subject_sample`
  (decoded payloads go to the model; schemas from `CHESHMHAYASH_SCHEMAS`)
- `CHESHMHAYASH_OVERVIEW_PERIOD=10s` — `serve --overview-period`: JSZ cache refresh interval
- `CHESHMHAYASH__HISTORY__ENABLED=false` — turn the overview history off (also `[history]` in settings.toml: window_seconds, max_samples_per_series, max_series_per_cluster, max_series_total)
- `CHESHMHAYASH_COMPONENTS=api,ui,notify` — `serve --components`
- `LOG_LEVEL=info|debug|warn|error` — `--log-level` (invalid value is fatal)
- `CHESHMHAYASH__AUTH__ENABLED=true` — turn OIDC on (see settings.toml
  for the rest of the keys; slices are comma-separated, MCP keys use
  the `…__MCP_KEYS__0__VALUE` indexed form)
- `CHESHMHAYASH__AUTH__MODE=jwt` — switch auth from the cookie login flow
  (`oidc`, default) to per-request bearer-JWT validation: cheshmhayash runs
  no login, just verifies the `Authorization: Bearer` access token a
  "builtin oauth" gateway forwards (against `auth.oidc.issuer`) and reads
  its claims for the same allowlists. Only issuer + an allowlist required;
  optional `…__AUTH__JWT__AUDIENCES=a,b` restricts accepted `aud` values
- `CHESHMHAYASH__AUTH__MCP_OAUTH__ENABLED=true` +
  `…__MCP_OAUTH__RESOURCE=https://host/mcp` — accept same-issuer OIDC
  access tokens at `/mcp` (requires `AUTH__ENABLED=true`);
  `…__MCP_OAUTH__SKIP_AUDIENCE_CHECK=true` drops the RFC 8707 `aud` pin
  for IdPs that can't mint resource audiences (sig/iss/exp + allowlist
  still enforced)
- `CHESHMHAYASH__AUTH__MCP_JWT__ENABLED=true` — third `/mcp` path: decode
  a bearer JWT's claims WITHOUT any verification (no sig/iss/aud/exp) and
  run them through the allowlist. Trust-the-gateway only — claims are
  forgeable by anyone who can reach `/mcp` directly

`$SYS.REQ.*` only flows when the connection is bound to the system
account. Without sys creds, server-discovery endpoints time out and the
cluster-wide JS overview comes back empty. The cluster-wide JS overview
uses `$SYS.REQ.SERVER.PING.JSZ` so it gets per-account detail across the
whole cluster.

## HTTP API

| Method      | Path | Notes |
| ---         | --- | --- |
| `GET`       | `/healthz` | liveness — always 204, never touches NATS |
| `GET`       | `/readyz` | per-cluster connection status + overview refresh age; 503 only when no cluster is connected |
| `GET`       | `/metrics` | Prometheus (`internal/metrics`): refresh duration/failures, SSE streams, taps, notify sent/failed/dropped |
| `GET`       | `/api/admin/clusters` | configured cluster names |
| `GET`       | `/api/admin/clusters/{c}/servers` | `$SYS.REQ.SERVER.PING` |
| `GET`       | `/api/admin/clusters/{c}/servers/{endpoint}` | PING for one endpoint (VARZ/CONNZ/…) |
| `GET`       | `/api/admin/clusters/{c}/servers/{id}/{endpoint}` | targeted server query |
| `GET`       | `/api/admin/clusters/{c}/accounts/{account}/{endpoint}` | account-scoped |
| `POST`      | `…/servers/{id}/actions/reload` \| `…/lame-duck` \| `…/kick` | server actions |
| `GET`       | `/api/jsm/clusters/{c}/overview` | cached overview · `?live=true` bypasses |
| `GET`       | `/api/jsm/clusters/{c}/overview/stream` | SSE — frame per cache tick + 20s heartbeats |
| `GET`       | `/api/jsm/clusters/{c}/health` | `internal/health` findings over the cached overview · `?min_idle=&min_pending=&live=` |
| `GET`       | `/api/jsm/clusters/{c}/history` | bounded overview history: coverage + top-5 backlog growth + totals |
| `GET`       | `/api/jsm/clusters/{c}/history/servers` | per-server JS API rates + the traffic-limitation note |
| `GET`       | `/api/jsm/clusters/{c}/history/streams/{s}?account=` | stream storage trend |
| `GET`       | `/api/jsm/clusters/{c}/history/consumers/{con}?account=&stream=` | pending vs ack-pending trend |
| `GET\|PUT\|DELETE` | `/api/jsm/clusters/{c}/streams/{s}` | info / update / delete |
| `POST`      | `…/streams/{s}/purge?confirm=true` | drop all messages |
| `POST`      | `/api/jsm/clusters/{c}/actions/meta-stepdown?confirm=true` | force meta raft re-election |
| `POST`      | `…/streams/{s}/actions/stepdown?confirm=true` | force stream raft re-election |
| `POST`      | `…/streams/{s}/consumers/{con}/actions/stepdown?confirm=true` | force consumer raft re-election |
| `GET\|DELETE` | `…/streams/{s}/consumers/{con}` | info / delete (409 when `ops/protect` protects it) |
| `POST\|GET\|DELETE` | `/mcp` | MCP Streamable HTTP transport (POST = JSON-RPC; GET = server SSE stream; DELETE = end session) |
| `GET`       | `/.well-known/oauth-protected-resource[/mcp]` | RFC 9728 metadata — points MCP clients at the IdP (when `auth.mcp_oauth` on) |
| `GET`       | `/api/auth/login` | redirect to OIDC IdP (auth on) |
| `GET`       | `/api/auth/callback` | OIDC redirect target |
| `POST`      | `/api/auth/logout` | clear session cookie |
| `GET`       | `/api/auth/me` | identity probe — 200 / 401 / 404 (when off) |

Destructive verbs require `?confirm=true`; without it the server returns
`428 Precondition Required`.

`handler.Mux` is same-origin: no CORS, `http.CrossOriginProtection`
refuses cross-origin browser writes (403), and `securityHeaders` sets the
CSP (`'unsafe-inline'` styles are for CodeMirror; the e2e smoke spec
fails on any CSP violation) plus nosniff / DENY / Referrer-Policy.
`MCPMux` keeps open CORS (`mcpCORS`) because `/mcp` uses bearer tokens.
`upstreamError` maps `natsx.ErrInvalidToken` → 400, no responders → 503,
timeout → 504, else 502. `httpserver.New` sets ReadHeader/Read/Idle
timeouts and never a WriteTimeout (SSE). SSE handlers flush through
`http.ResponseController` (`statusRecorder` has `Unwrap`).

## Subsystems

- **Overview cache** (`internal/natsx/cache.go`) — one goroutine per
  cluster issues `$SYS.REQ.SERVER.PING.JSZ` every
  `CHESHMHAYASH_OVERVIEW_PERIOD`, caches the marshalled snapshot, and
  fans it out to SSE subscribers on buffered channels (slow consumers
  drop frames rather than block the refresher).
- **Overview history** (`internal/history/`) — bounded, per-cluster
  15-minute in-memory trends fed by the cache's refreshes via
  `OverviewCache.SetSink` (runs after the SSE broadcast): zero added NATS
  requests and zero overview payload, proved on the wire by
  `TestOverviewCacheSinkAddsNoNATSRequests`. Resources are deduplicated
  across per-server replies by (account, stream, consumer), leader copy
  first; a changed `created` resets a series. A stream or consumer
  missing from a complete tick is dropped on that tick (it stops being
  ranked); a partial tick drops nothing. A tick is partial when fewer
  servers answered than the most of any non-empty tick in the last
  `replyBaseline` (1 min), so the flag clears by itself a minute after a
  scale-down and a tick with no replies never lowers the baseline.
  Memory is capped (defaults: 720 samples/series, 1500 series/cluster,
  6000 total). Over a cap a new series may only evict a series that its
  cluster's latest tick did not carry; otherwise it is refused, so the
  series that have history keep it (a tick refreshes existing series
  before it creates new ones). The caps apply to stream and consumer
  series only — the per-server and
  totals series are pinned and survive an over-cap cluster. The
  `/history` endpoints report coverage honestly — gaps, partial/failed
  refreshes and evictions are stated, never drawn as zeros — and both
  flags age out with the window. Growth is judged on the backlog total
  (pending + ack-pending); a total slope below `MinGrowthPerMin` is a
  flat or shrinking backlog and is not ranked. The pending and
  ack-pending rates keep their sign.
  **The sink must be attached with `SetSink` before `Start`**: the
  refreshers read it unsynchronised (`serve` creates the cache, calls
  `startHistory`, then starts it). `[history].enabled = false` turns it
  off (the routes answer 503). **Limitation:** JSZ replies carry no
  NATS-traffic or connection counters (verified: no `statsz`), so traffic rates and
  active connections cannot be charted without extra VARZ/CONNZ
  monitoring requests; the UI documents this and charts JetStream API
  rates instead. No persistence.
- **MCP** (`internal/mcp/`) — built on `github.com/modelcontextprotocol/go-sdk`,
  which owns the protocol (version negotiation, ping, cancellation,
  concurrent calls, sessions). `NewServer` registers each `tool` with the
  SDK's low-level `Server.AddTool`, so the hand-written JSON Schemas go out
  unchanged and handlers decode raw arguments (unknown fields refused); a
  handler error becomes an `isError` result. `destructive` sets
  `destructiveHint`, every other tool gets `readOnlyHint`. `RunStdio`/`Serve`
  run one session; `HTTPHandler` is the Streamable HTTP handler behind
  `originGuard` (the SDK has no Origin allow list), wrapped by
  `handler.MCPMux` + `auth.MCPMiddleware`. Tools live in `tools.go`;
  destructive ones gate on the `write` flag that `mcp --write` passes to
  `mcp.NewServer`.
- **Notify** (`internal/notify/`) — subscribes to
  `$JS.EVENT.ADVISORY.>` and the `$SYS.ACCOUNT.*.JETSTREAM.EVENT.ADVISORY.>`
  bridge on every cluster, classifies events in `classify.go`, sends to
  Slack/Mattermost/Matrix as `{"text": "…"}` via `webhook.go`. Best-
  effort — permission denials are logged, not fatal. The NATS callback
  only queues: one worker per provider reads a bounded queue (`worker.go`;
  full ⇒ drop + count + rate-limited log), and `Close` waits up to 5s for
  queued sends before cancelling them.
- **Context and shutdown** — every `natsx.Cluster` request method takes a
  `ctx` first (handlers pass `r.Context()`, MCP tools their ctx); the
  configured request/discovery timeouts stay the upper bound and the end
  of the window is still `nats.ErrTimeout`. `serve` shuts down in order:
  HTTP server → `OverviewCache.Stop` (joins the refreshers) → notifier →
  NATS connections.
- **Auth** (`internal/auth/`) — OIDC login flow (`/api/auth/{login,
  callback,logout,me}`) with PKCE + state + nonce, allowlist gate on
  email / domain / group claims, and HMAC-SHA256-signed cookie sessions
  (no DB). Two roles: `authorize()` resolves each session to `admin`
  (read + write) or `readonly` (GET only). `admin` ⇔ identity matches the
  `[auth.access.admin]` allowlist; everyone else who passes the sign-in
  allowlist is `readonly`. When `[auth.access.admin]` is empty, every
  signed-in user is `admin` (pre-role default). The middleware enforces
  it by HTTP method — any `POST/PUT/PATCH/DELETE` under `/api/` needs the
  `admin` role (403 otherwise), so write gating is automatic for new
  routes. The role rides in `/api/auth/me` (`"role"`); the SPA hides
  destructive controls for `readonly`. **Auth mode** (`auth.mode`) selects
  how that identity is obtained: `oidc` (default) runs the login flow above;
  `jwt` (`bearer.go`) skips login entirely and validates an
  `Authorization: Bearer` access-token JWT on every request — the same
  verify → `sessionFromIDToken` → `authorize()` path as MCP OAuth, reusing
  `auth.oidc.issuer` for JWKS — for deployments fronted by a "builtin oauth"
  gateway. In jwt mode only `/api/auth/me` is registered (it resolves from
  the token and reports `"mode":"jwt"` so the SPA drops the login/logout
  affordances); there are no `/login`, `/callback`, `/logout`, or cookies.
  `MCPMiddleware` gates `/mcp`: it
  accepts a static bearer key from `auth.mcp_keys` (constant-time) and,
  when `auth.mcp_oauth.enabled`, also an OIDC **access-token JWT** from the
  same issuer as the UI — validated by `mcpVerifier` + an audience check
  (`mcp_oauth.go`), then the same `authorize()` allowlist. With OIDC-MCP on
  the server advertises OAuth 2.0 Protected Resource Metadata (RFC 9728) at
  `/.well-known/oauth-protected-resource[/mcp]` and sends
  `WWW-Authenticate: Bearer resource_metadata=…` on 401 so spec-compliant
  MCP clients self-discover the IdP; token audience is validated (RFC 8707)
  against `auth.mcp_oauth.resource` to block confused-deputy replay, so
  Keycloak must mint access tokens whose `aud` includes it —
  `auth.mcp_oauth.skip_audience_check = true` opts out of the `aud` pin
  (sig/iss/exp + allowlist still enforced) for IdPs without an audience
  mapper. A third path, `auth.mcp_jwt` (`mcp_jwt.go`), decodes a bearer
  JWT's claims with NO verification at all and runs them through the same
  allowlist — trust-the-gateway mode, tried last after static keys and
  OIDC verify. MCP **write**
  tools stay gated by `mcp --write` / `CHESHMHAYASH_MCP_WRITE` (startup), not by
  identity — a follow-up. stdio MCP stays open. Auth is fully off when
  `auth.enabled = false` (the default).

## Tech / versions

- Go 1.27.x, stdlib `net/http` (1.22+ pattern syntax), `log/slog`
- `github.com/urfave/cli/v3` for the command tree
- Operations: `nats-io/jsm.go`, `robfig/cron/v3`, `labstack/echo/v5` (bot
  HTTP), `prometheus/client_golang` (`cheshmhayash_ops_*` metrics),
  mattermost's WebSocket client; tests embed `nats-server/v2`
- `github.com/nats-io/nats.go v1.56.x`
- `github.com/modelcontextprotocol/go-sdk` v1.9.x for the MCP server
- `github.com/knadh/koanf/v2` for config (struct defaults → toml → env)
- React 19, TypeScript 7, Vite 8, CodeMirror 6 (`@uiw/react-codemirror`,
  `@codemirror/lang-json`, `@codemirror/theme-one-dark`)
- Biome 2.x is the frontend lint + formatter (`frontend/biome.jsonc`,
  replaces ESLint/Prettier); `tsc -b` still owns type checking
- Runtime image: `gcr.io/distroless/static-debian13:nonroot`
- License: Apache-2.0
- Chart published to `oci://ghcr.io/1995parham/cheshmhayash-chart`,
  image to `ghcr.io/1995parham/cheshmhayash`. Release workflow scans the
  image digest with Grype (fixable CRITICAL fails), then cosign-signs the
  image and the chart digest keyless; buildx already attaches SBOM +
  provenance. Workflow permissions are `contents: read`; each job asks for
  its own write scopes.
- Every GitHub Action is pinned by commit SHA with the version in a
  trailing comment (Dependabot bumps both); golangci-lint and govulncheck
  are pinned by version in `ci.yaml`.
- The chart has `values.schema.json`; a new value needs an entry there,
  and `chart/cheshmhayash-chart/ci/typical-values.yaml` is rendered by CI.

## Conventions

- **Lint on every change** before staging:
  `golangci-lint run` (the single source of truth for Go — it also
  reports gofmt/goimports formatting and runs `go vet`; config in
  `.golangci.yml` enables ~all linters minus documented dogma), `go test
  -race ./...`, and in `frontend/`: `npm run ci` (Biome lint + format),
  `npm run typecheck` (`tsc -b`), `npm test` (Vitest), `npx vite build`.
  Zero warnings, zero issues — the CI workflow runs the same set, plus
  govulncheck, the e2e suite and `helm lint`/`helm template`. `golangci-lint fmt` and
  `npm run lint:fix` auto-fix formatting on each side.
- Backend handlers pass NATS replies through as `json.RawMessage` —
  don't unmarshal + re-marshal, it loses field ordering and number
  precision.
- Frontend treats responses as opaque except for the fields it renders.
  Add to `frontend/src/types.ts` only when a new component needs the
  shape.
- New SYS or JS subject: add a thin method to `internal/natsx/`, expose
  via `internal/handler/`, register a tool in `internal/mcp/tools.go`,
  then call from `frontend/src/api.ts`. A natsx method that joins a name
  into a subject checks it with `natsx.ValidToken` first (leading `-`
  stays valid: ops deletes such consumers), so HTTP and MCP both refuse.
- Cluster-wide aggregation (per-account / per-stream / per-consumer)
  happens client-side in `frontend/src/api.ts#aggregateOverview` from
  the single `/overview` payload. The server keeps only bounded,
  in-memory state that a restart may lose: the overview cache and the
  overview history (`internal/history`, accepted 2026-12-06). Add no
  other server state or persistence.
- Chart version + appVersion bump together on every release; the
  release workflow rewrites Chart.yaml `appVersion` to match the
  pushed tag.

## Frontend dev tips

- `npm run typecheck` runs `tsc -b --noEmit` over both project
  references. Faster than `npm run build` for type errors.
- Each tab view and `StreamEditor` (CodeMirror, ~430 kB) load with
  `React.lazy`, so `index-*.js` holds only the shell (~250 kB). Keep a
  new tab lazy in `App.tsx`. Each tab sits in an `ErrorBoundary` (one
  more wraps the whole panel) that shows the error and a retry.
- Lucide icons are tree-shakeable — import named (`import { X } from
  "lucide-react"`), never `import *`. Brand glyphs (GitHub) aren't in
  lucide; inline a small SVG (see `Footer.tsx`).
- `useOverviewStream(cluster, refreshKey)` returns
  `{overview, status, lastUpdate, lastError}`; the `<StreamStatus>` pill
  renders `live` / `polling` / `connecting` / `disconnected`.
