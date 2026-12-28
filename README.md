# cheshmhayash 👀

<p align="center">
  <img src="./banner.png" alt="cheshmhayash" width="640" />
</p>

<p align="center">
  <a href="https://github.com/1995parham/cheshmhayash/actions/workflows/ci.yaml"><img alt="ci" src="https://img.shields.io/github/actions/workflow/status/1995parham/cheshmhayash/ci.yaml?label=ci&logo=github&style=for-the-badge&branch=main" /></a>
  <img alt="Go" src="https://img.shields.io/github/go-mod/go-version/1995parham/cheshmhayash?style=for-the-badge&logo=go" />
  <img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-blue?style=for-the-badge" />
</p>

<p align="center">
  <a href="https://1995parham.me/cheshmhayash/"><b>Documentation</b></a> ·
  <a href="https://1995parham.me/cheshmhayash/demo/"><b>Live demo</b></a>
</p>

## Introduction

`cheshmhayash` is a NATS administration dashboard and HTTP gateway. It talks
to your clusters **over the NATS protocol itself** — the same system-account
channels (`$SYS.REQ.*`) and JetStream API (`$JS.API.*`) that
[`natscli`](https://github.com/nats-io/natscli) uses — and exposes them as
plain HTTP + JSON for browsers, scripts, and internal tooling.

Because every endpoint is served through a single authenticated NATS
connection, you do **not** need the server's HTTP monitoring port (`:8222`)
open; only the client port (`:4222`, or wherever) is required.

It is a Swiss Army knife for NATS in one binary: the dashboard (`serve`),
an MCP server for LLM agents (`mcp`), protobuf-aware `sub` / `pub`
commands that decode payloads with schemas loaded at run time, and
JetStream operations — find and safely clean up stale consumers, ghost
peers and risky streams, by hand or from a scheduled chat bot (`consumer`,
`peer`, `stream`, `bot`; see [docs/operations.md](docs/operations.md)).

## Screenshots

<table>
  <tr>
    <td width="33%">
      <a href="./docs/screenshots/01-servers.png"><img src="./docs/screenshots/01-servers.png" alt="Servers view" /></a>
      <p align="center"><sub><b>Servers</b> — per-server stats card grid with JS leader badge.</sub></p>
    </td>
    <td width="33%">
      <a href="./docs/screenshots/02-jetstream.png"><img src="./docs/screenshots/02-jetstream.png" alt="JetStream view" /></a>
      <p align="center"><sub><b>JetStream</b> — cluster-wide overview, accounts table, drill-in streams. Live SSE indicator top-right.</sub></p>
    </td>
    <td width="33%">
      <a href="./docs/screenshots/03-topology.png"><img src="./docs/screenshots/03-topology.png" alt="Topology view" /></a>
      <p align="center"><sub><b>Topology</b> — raft-group polygons connecting the servers (meta in amber, streams in green, consumers in blue).</sub></p>
    </td>
  </tr>
</table>

## Features

### Read endpoints

Responses are forwarded verbatim from the NATS server — the JSON payload is
the same one you would get from the HTTP monitoring interface.

- Cluster-wide server discovery (`$SYS.REQ.SERVER.PING`)
- Targeted per-server endpoints: `VARZ`, `CONNZ`, `ROUTEZ`, `GATEWAYZ`,
  `LEAFZ`, `SUBSZ`, `JSZ`, `ACCOUNTZ`, `HEALTHZ`, `STATSZ`
- Account-scoped endpoints: `CONNZ`, `LEAFZ`, `SUBSZ`, `JSZ`, `INFO`
- Cluster-wide JetStream overview built from
  `$SYS.REQ.SERVER.PING.JSZ` — every account, every stream, every
  consumer, in a single round-trip
- JetStream: list streams, stream info, list consumers, consumer info
- 15-minute trends of the overview: which consumer backlogs are growing,
  stream storage, and per-server JetStream API activity

### Actions

- Server: config reload, lame-duck mode, kick a connection by CID
- JetStream: **edit** stream config (CodeMirror JSON editor with syntax
  highlighting), **step down** meta/stream/consumer raft leader, purge,
  delete, delete consumer

Destructive JetStream actions require `?confirm=true`; without it the
server responds with `428 Precondition Required`. Deleting a consumer
that carries the metadata `cheshmhayash.io/managed` (NACK, Terraform,
GitOps) is refused with `409 Conflict`, in the API and in the MCP tool.

The API is same-origin only: it sends no CORS headers and refuses a
`POST`/`PUT`/`PATCH`/`DELETE` that a browser sends from another origin,
so another site cannot use a signed-in session. Responses carry a
`Content-Security-Policy` and the usual hardening headers. A stream,
consumer, server or account name with a `.`, `*`, `>` or whitespace is a
`400`; no responders from NATS is a `503`.

### Real-time + LLM integration

- Per-cluster JSZ overview is refreshed in the background and pushed to
  the SPA over SSE — the panel updates in real time, with a small
  `live` / `polling` / `disconnected` indicator next to each view.
- **MCP server** as its own subcommand (`cheshmhayash mcp`). Speaks the Model
  Context Protocol over both stdio (default) and HTTP Streamable
  (`--http`, `/mcp`) so LLM agents (Claude Desktop, Cursor, etc.) can
  inspect and operate the cluster as tools. Built on the official MCP Go
  SDK: version negotiation, `Mcp-Session-Id` sessions (or `--stateless`),
  cancellation, tool annotations, and an `Origin` allow list
  (`--allowed-origin`). Read-only by default; destructive verbs gate on
  `CHESHMHAYASH_MCP_WRITE=1`.
- **Webhook notifications** to Slack / Mattermost / Matrix (via hookshot
  bridge): subscribes to `$JS.EVENT.ADVISORY.>` and surfaces stream /
  consumer create / delete / update / leader-elected / quorum-lost as
  chat messages. Config under `[[notify]]`.

## Protobuf-aware pub/sub

`cheshmhayash sub` and `cheshmhayash pub` work like `nats sub` / `nats pub`,
but they decode and encode protobuf with schemas that are loaded at run
time, so private `.proto` files never have to be compiled into the binary.

```sh
# Decode with the subject rules; wildcards work
cheshmhayash sub --schemas schemas.toml 'ride.>'

# Force a type, show headers, emit JSON lines for jq
cheshmhayash sub -t backend:ride.Accept -H -o json ride.accepted | jq .payload

# JSON in, protobuf on the wire; --request prints the decoded reply
cheshmhayash pub --schemas schemas.toml ride.accepted '{"ride_id":"42"}'

# Inspect: sources, message names, fields, and what a subject decodes as
cheshmhayash schema list
cheshmhayash schema messages accept
cheshmhayash schema show backend:ride.Accept
cheshmhayash schema resolve ride.accepted
cheshmhayash schema check          # non-zero exit on a broken rule (for CI)
```

A payload's type comes from `--type`, then the `Proto-Type` message header,
then the first matching subject rule. A payload without a type is shown as
JSON, text, a schemaless protobuf dump keyed by field number, or base64. A
schema that does not fit still shows the payload, with a note; unknown
fields are reported as schema drift. `sub` uses core NATS only and never
creates a JetStream consumer, so it is safe on production streams.

Schemas live in `[schemas]` of `settings.toml` or in standalone files passed
with `--schemas` (repeatable, also `CHESHMHAYASH_SCHEMAS`) — a private
repository can ship one next to its descriptor sets:

```toml
type_header = "Proto-Type"     # optional; "-" turns the header lookup off

[[sources]]
name = "backend"               # messages are referred to as backend:pkg.Message
type = "descriptor_set"        # protoc --include_imports --descriptor_set_out / buf build -o
path = "backend.binpb"         # relative to this file
repository = "https://github.com/acme/backend-proto"  # optional; the Tap tab links to it

[[sources]]
name = "map"
type = "proto_dir"             # compile every .proto under path at start
path = "../map-proto/pb"
import_paths = ["third_party"] # more import roots, e.g. googleapis

[[subjects]]
match = "ride.>"               # NATS wildcards; the first match wins
message = "backend:ride.Event"
```

Each source keeps its own registry, so two repositories that both declare
`package ride;` can be loaded side by side. In a `proto_dir` source, a file
that does not compile is skipped (and reported by `schema list -v`) instead
of failing the whole source.

The MCP server can do the same for an LLM: `cheshmhayash mcp
--allow-sampling` (or `CHESHMHAYASH_MCP_SAMPLE=1`, `mcp.allowSampling` in
the chart) registers `subject_sample`, which returns a few decoded messages
of a subject. It is off by default because payloads reach the model.

`--cluster` picks a cluster from `settings.toml`; `--server`, `--user`,
`--password` and `--creds` (or `NATS_URL`, …) connect without one. The Helm
chart can mount a schemas folder from a ConfigMap or an image
(`schemas.*` values), so `kubectl exec deploy/<release> -- /app/cheshmhayash
sub …` decodes in the cluster.

## Live tap

The dashboard's **Tap** tab streams the messages of a subject, decoded with
the same schemas as `sub` (protobuf, JSON, text, a schemaless protobuf dump
or base64). It uses core NATS and creates no JetStream consumer. It shows
message content, so it is off until you turn it on, and every tap is logged:

```toml
[tap]
enabled = true
allow = ["orders.>", "payments.*.created"]  # a tap must stay inside one of these
max_rate = 20                # messages per second per browser; the rest are counted as skipped
max_duration_seconds = 600   # a tap closes after this long
max_taps = 10                # concurrent taps per dashboard process
role = "admin"               # with auth on: "admin" (default) or "readonly"
custom_login = false         # true lets people type a NATS user and password in the Tap tab
```

A subscription sees only the messages of the account its login is in, and
the cluster's own login is usually the system account, which carries no
application messages. So give the cluster a tap account per application
account; the Tap tab lets you pick one:

```toml
[[nats.tap_accounts]]          # after the cluster's [[nats]] keys
name = "apps"                  # shown in the Tap tab
user = "tap"                   # a user of the application account
password = "..."               # or creds_file; none means anonymous
```

With `custom_login = true`, the account list also has "other login…",
where a person types a NATS user and password. The browser sends them in
request headers, and the dashboard uses them for that one tap only and
stores nothing. It is off by default, because it lets dashboard users try
NATS logins.

In the chart, the same settings are `tap.*`, and a cluster takes
`tapAccounts` with an `existingSecret` each.

## JetStream health

The dashboard's **Health** tab lists what misbehaves, most severe first,
from the overview that the dashboard already caches (no extra NATS
traffic). It uses the same rules as `consumer scan`, `peer check` and
`stream report`:

| Severity | Finding |
| --- | --- |
| critical | a consumer at `max_ack_pending` (the server delivers nothing more) |
| critical | a stream near `max_bytes`/`max_msgs` with `discard: new` (publishes fail at the limit) |
| critical | a stream or consumer Raft group with no leader |
| critical | a ghost peer: offline in every Raft group that names it, leading none |
| warning | a stale consumer: a backlog and no ack for longer than "stale after" (24h by default) |
| warning | a limits stream with no `max_age`, `max_bytes` or `max_msgs` |
| warning | a Raft group with an offline or lagging replica; a lagging peer |
| info | a stream with one replica; a stream near a limit with `discard: old` |

![Health tab on a test cluster with one server stopped](./docs/screenshots/04-health.png)

A stale consumer that another active consumer replaces on the same filter
is marked as its likely old name, and a consumer that NACK, Terraform or
GitOps owns is marked `managed`. The tab also shows each Raft peer's
standing and the stream placement per server. The same report is
`GET /api/jsm/clusters/{c}/health?min_idle=24h&min_pending=1` and the
MCP tool `jetstream_health`. The Health tab only shows the findings; cleanup
goes through `consumer scan` and `consumer apply`.

## Trends

The **Trends** tab charts the last 15 minutes of the overview, taken from
the refreshes the dashboard already makes, so it adds no NATS requests.

- **Fastest-growing pending backlogs**: the five consumers whose
  `num_pending + num_ack_pending` grows fastest, as a least-squares rate
  over their samples. A consumer that was recreated during the window is
  ranked on its latest incarnation only and is marked `reset`.
- **Consumer detail**: pending and ack-pending of the selected consumer.
  Each chart also has a data table for screen readers.
- **Stream storage**: messages and bytes of one stream.
- **Server activity**: JetStream API request rate per server. NATS
  traffic and connection counts are not part of the overview, so the tab
  says so instead of showing them.

A banner states how complete the data is: samples taken out of those
expected, failed or partial refreshes, gaps and evicted series. Nothing
missing is drawn as zero. The history is in memory only, so it is empty
after a restart and takes 15 minutes to fill. With several replicas each
one keeps its own history.

A consumer or stream that is deleted disappears from the trends on the
next complete refresh. The growth ranking needs at least 30 seconds of
samples.

The same data is `GET /api/jsm/clusters/{c}/history`. Set
`[history] enabled = false` or `CHESHMHAYASH__HISTORY__ENABLED=false` to
turn the history off; the routes then answer `503`.

## JetStream operations

```sh
cheshmhayash consumer scan --context prod-a --peer-context prod-b --emit-manifest cleanup.yaml
cheshmhayash consumer apply cleanup.yaml --dry-run     # re-verifies every consumer first
cheshmhayash consumer owner --subject 'orders.>'                # where did this subject's work move?
cheshmhayash peer check --context prod-a --ghosts-only
cheshmhayash stream report --context prod-a --format pretty
cheshmhayash bot serve                                 # schedules, chat, signed approvals, audit log
```

Cleanup works like a code review: scan → a manifest a person edits →
apply, and apply re-checks each consumer against live state just before it
deletes it. Auto-delete exists but is off by default, and consumers owned by
NACK, Terraform or GitOps are never deleted. These commands use NATS
contexts and their own YAML file (`--ops-config`); the chart runs the bot
with `bot.enabled: true`. An approve link from the bot is signed for one
manifest, works once and expires after `bot.approval_ttl` (24h by default);
slash commands use their own `bot.slash_token`. The details are in
[docs/operations.md](docs/operations.md).

## HTTP API

| Method | Path | Notes |
| --- | --- | --- |
| `GET` | `/api/admin/clusters` | configured cluster names |
| `GET` | `/api/admin/clusters/{c}/servers` | PING discovery |
| `GET` | `/api/admin/clusters/{c}/servers/{endpoint}` | PING + endpoint (e.g. `VARZ`) |
| `GET` | `/api/admin/clusters/{c}/servers/{id}/{endpoint}` | targeted server query |
| `GET` | `/api/admin/clusters/{c}/accounts/{account}/{endpoint}` | account-scoped |
| `POST` | `/api/admin/clusters/{c}/servers/{id}/actions/reload` | reload config |
| `POST` | `/api/admin/clusters/{c}/servers/{id}/actions/lame-duck` | graceful drain |
| `POST` | `/api/admin/clusters/{c}/servers/{id}/actions/kick` | body: `{"cid": N}` |
| `GET` | `/api/jsm/clusters/{c}/overview` | cluster-wide JetStream (sys-account) · pass `?live=true` to bypass cache |
| `GET` | `/api/jsm/clusters/{c}/overview/stream` | SSE — pushes a fresh overview on every cache refresh |
| `GET` | `/api/jsm/clusters/{c}/health` | findings over the cached overview · `?min_idle=24h&min_pending=1&live=true` |
| `GET` | `/api/jsm/clusters/{c}/history` | 15-minute trends: coverage, cluster totals, five fastest-growing consumer backlogs |
| `GET` | `/api/jsm/clusters/{c}/history/servers` | per-server JetStream API totals and rates |
| `GET` | `/api/jsm/clusters/{c}/history/streams/{s}?account=A` | storage trend of one stream |
| `GET` | `/api/jsm/clusters/{c}/history/consumers/{con}?account=A&stream=S` | pending vs ack-pending of one consumer |
| `GET` | `/api/jsm/clusters/{c}/streams?offset=N` | paginated |
| `GET` | `/api/jsm/clusters/{c}/streams/{s}` | stream info |
| `PUT` | `/api/jsm/clusters/{c}/streams/{s}` | full `StreamConfig` update |
| `POST` | `/api/jsm/clusters/{c}/streams/{s}/purge?confirm=true` | purge all messages |
| `DELETE` | `/api/jsm/clusters/{c}/streams/{s}?confirm=true` | delete stream |
| `POST` | `/api/jsm/clusters/{c}/actions/meta-stepdown?confirm=true` | force meta raft re-election |
| `POST` | `/api/jsm/clusters/{c}/streams/{s}/actions/stepdown?confirm=true` | force stream raft re-election |
| `GET` | `/api/jsm/clusters/{c}/streams/{s}/consumers?offset=N` | list consumers |
| `GET` | `/api/jsm/clusters/{c}/streams/{s}/consumers/{con}` | consumer info |
| `DELETE` | `/api/jsm/clusters/{c}/streams/{s}/consumers/{con}?confirm=true` | delete consumer · `409` when it is protected (`cheshmhayash.io/managed`) |
| `POST` | `/api/jsm/clusters/{c}/streams/{s}/consumers/{con}/actions/stepdown?confirm=true` | force consumer raft re-election |
| `POST` | `/mcp` | MCP Streamable HTTP — JSON-RPC 2.0 in body (`cheshmhayash mcp --http` only) |
| `GET` | `/mcp` | MCP SSE channel (server→client notifications; `mcp --http` only) |
| `DELETE` | `/mcp` | end the MCP session named by `Mcp-Session-Id` (`mcp --http` only) |
| `GET` | `/healthz` | liveness probe — always `204`, never looks at NATS |
| `GET` | `/readyz` | readiness: per cluster, connection status and age of the last overview refresh · `503` only when no cluster is connected |
| `GET` | `/metrics` | Prometheus metrics: overview refresh duration/failures per cluster, open SSE streams and taps, notify sent/failed/dropped per provider |

## Configuration

Settings start from the Go defaults in `internal/config/default.go`, overlaid with an optional
`settings.toml`, and finally with environment variables prefixed
`CHESHMHAYASH__` (double-underscore separates nested keys; list elements
are indexed, e.g. `CHESHMHAYASH__NATS__0__USER`).

```toml
[server]
host = "0.0.0.0"
port = 1378

# Each [[nats]] block describes a cluster to administer. The `url` points
# at the client port. Administrative endpoints ($SYS.REQ.*) require the
# connection to be authenticated against the system account.
[[nats]]
name = "local"
url = "nats://127.0.0.1:4222"
# creds_file = "./sys.creds"
# user = "admin"
# password = "changeme"
# request_timeout_ms = 2000     # single-reply request timeout
# discovery_timeout_ms = 500    # window for multi-reply collection

# Webhook notifications — one entry per chat destination. `provider` is
# one of slack | mattermost | matrix (Matrix expects a Slack-compatible
# bridge such as matrix-hookshot or maubot/webhook).
# [[notify]]
# provider = "slack"
# url = "https://hooks.slack.com/services/T000/B000/XXX"
# channel = "#nats-events"        # optional
# username = "cheshmhayash"        # optional

# 15-minute overview history behind the Trends tab. Off means no
# recording and 503 from the /history routes.
# [history]
# enabled = true                # default
# window_seconds = 900
# max_samples_per_series = 720
# max_series_per_cluster = 1500
# max_series_total = 6000
```

`CHESHMHAYASH_OVERVIEW_PERIOD` (Go duration, default `10s`) controls how
often the background JSZ cache refreshes. `CHESHMHAYASH_MCP_WRITE=1`
exposes the destructive MCP tools. `CHESHMHAYASH__HISTORY__ENABLED=false`
turns the overview history off.

### System-account requirement

`$SYS.REQ.*` subjects are only routed when the connecting client is bound
to the server's system account. Without system-account credentials, admin
endpoints time out and the cluster-wide JetStream overview comes back
empty. The per-account `$JS.API.*` endpoints (list streams, stream info,
update/purge/delete, consumers) run against whichever account the
credentials grant; they will return `JetStream not enabled` (err_code
10039) on a connection bound to `$SYS`.

## Tech stack

- **Backend** — Go 1.27, stdlib `net/http` (1.22+ pattern syntax),
  `log/slog`, [`nats.go`](https://github.com/nats-io/nats.go) v1.56,
  [`koanf`](https://github.com/knadh/koanf) v2 for config.
- **Frontend** — React 19 + TypeScript 7 on Vite 8. JSON editor uses
  CodeMirror 6 (`@uiw/react-codemirror`, `@codemirror/lang-json`,
  `@codemirror/theme-one-dark`).
- **Runtime image** — `gcr.io/distroless/static-debian13:nonroot` (~10 MB).

## Running

### Local

```sh
# Backend (dashboard)
go run ./cmd/cheshmhayash serve       # serves API + built SPA on :1378

# Frontend (dev — separate terminal)
cd frontend && npm install
npm run dev                           # HMR on :5173, /api proxied to :1378
```

One binary holds every component; the subcommand picks which one runs.
For a production build:

```sh
cd frontend && npm install && npm run build
go build -o ./bin/cheshmhayash ./cmd/cheshmhayash
./bin/cheshmhayash serve              # http://127.0.0.1:1378
```

`serve --components` selects the parts of the dashboard (`api`, `ui`,
`notify`; all by default, also via `CHESHMHAYASH_COMPONENTS`):

```sh
./bin/cheshmhayash serve --components api,ui   # no webhook notifier
./bin/cheshmhayash serve --components notify   # notifier only (+ /healthz, /readyz, /metrics)
```

The MCP server is the `mcp` subcommand — stdio by default, `--http` for the
Streamable HTTP transport:

```sh
./bin/cheshmhayash mcp                # stdio (Claude Desktop, Cursor, …)
./bin/cheshmhayash mcp --http         # POST /mcp on server.host:port
./bin/cheshmhayash mcp --write        # also register destructive tools
./bin/cheshmhayash mcp --http --stateless   # no sessions: replicas need no sticky sessions
./bin/cheshmhayash mcp --http --allowed-origin http://localhost:6274   # let a browser origin call /mcp
```

With `--http`, a request whose `Origin` header is not on the
`--allowed-origin` list (`CHESHMHAYASH_MCP_ALLOWED_ORIGINS`) gets `403`;
requests without `Origin` (MCP clients, curl) pass.

### Docker

```sh
docker build -t cheshmhayash .
docker run --rm -p 1378:1378 \
    -v "$PWD/settings.toml:/app/settings.toml:ro" \
    cheshmhayash
# the MCP server from the same image
docker run --rm -p 8080:8080 \
    -v "$PWD/settings.toml:/app/settings.toml:ro" \
    cheshmhayash mcp --http --addr :8080
```

### Kubernetes (Helm)

The chart lives in `chart/cheshmhayash-chart/` and is published as an OCI
artifact to GHCR on every tagged release.

```sh
# install from GHCR
helm install panel \
  oci://ghcr.io/1995parham/cheshmhayash-chart \
  --version 2.0.0 \
  -f my-values.yaml

# or from a local checkout
helm install panel chart/cheshmhayash-chart -f my-values.yaml
```

Clusters and authentication mode are declared in `values.yaml`. Each entry
becomes a `[[nats]]` block. `auth` accepts exactly one of three modes —
`userPassword` (chart-managed Secret), `existingSecret` (env vars from an
external Secret), or `credsFileSecret` (a `.creds` file mounted read-only):

```yaml
clusters:
  - name: prod
    url: nats://nats.nats.svc.cluster.local:4222
    auth:
      existingSecret:
        name: nats-prod-creds
        userKey: user
        passwordKey: password
```

The chart deploys the dashboard, and `components` selects its parts
(`api`, `ui`, `notify`). The MCP HTTP server ships as an opt-in workload —
set `mcp.enabled: true` to add a `cheshmhayash mcp --http` Deployment +
Service. It reuses the same image,
`settings.toml` and NATS auth; `/mcp` auth is configured under
`auth.mcpKeys` / `auth.mcpOauth` / `auth.mcpJwt`, and write tools gate on
`mcp.write`:

```yaml
mcp:
  enabled: true
  port: 8080
  write: false
```

The dashboard's readiness probe calls `/readyz`, and liveness and startup
call `/healthz`. Set `serviceMonitor.enabled: true` to have the Prometheus
Operator scrape `/metrics`.

`values.schema.json` checks the types of the values, so a typo such as
`tap.role: root` fails at `helm install`. Pin the image by digest with
`image.digest: sha256:…` (it wins over `image.tag`). Release images and
charts are cosign-signed (keyless, from the release workflow), and each
pushed image digest is scanned with Grype before it is signed:

```sh
cosign verify ghcr.io/1995parham/cheshmhayash:latest \
  --certificate-identity-regexp '^https://github.com/1995parham/cheshmhayash/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Development

```sh
# backend — golangci-lint is the single source of truth for Go: it runs
# gofmt/goimports and go vet too, so there are no separate fmt/vet steps.
golangci-lint run
go test -race ./...

# frontend — Biome is the single lint + format tool (replaces ESLint/Prettier)
cd frontend
npm run ci          # biome lint + format check
npm run typecheck
npm test            # vitest unit tests (src/**/*.test.ts)
npm run build

# browser e2e (CI runs it too) — embedded NATS + built SPA + Playwright
cd ..
go test -tags e2e ./test/e2e
```

A `docker-compose.yml` is included for spinning up a local NATS server
with monitoring enabled, so the dashboard has something to talk to.

## License

Free and open source **forever**, just like
[NATS](https://nats.io). Released under the
[Apache License 2.0](LICENSE) — see the file for details.

---

<p align="center">
  Built with ❤️ by <a href="https://github.com/1995parham">@1995parham</a> ·
  <a href="https://github.com/1995parham/cheshmhayash">1995parham/cheshmhayash</a>
</p>
