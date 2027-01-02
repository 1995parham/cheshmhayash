# cheshmhayash 👀

<p align="center">
  <img src=".github/assets/banner.webp" alt="cheshmhayash: a panda watches the charts of many servers" width="880">
</p>

<p align="center">
  <a href="https://github.com/1995parham/cheshmhayash/actions/workflows/ci.yaml"><img src="https://img.shields.io/github/actions/workflow/status/1995parham/cheshmhayash/ci.yaml?branch=main&style=flat-square&label=ci" alt="ci"></a>
  <a href="https://github.com/1995parham/cheshmhayash/tags"><img src="https://img.shields.io/github/v/tag/1995parham/cheshmhayash?style=flat-square&color=3b82f6&label=version" alt="version"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/1995parham/cheshmhayash?style=flat-square&color=2dd4bf" alt="Go"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-f59e0b?style=flat-square" alt="license"></a>
</p>

<p align="center">
  <a href="https://1995parham.me/cheshmhayash/demo/"><b>Live demo</b></a> ·
  <a href="https://1995parham.me/cheshmhayash/"><b>Documentation</b></a> ·
  <a href="README.es-ES.md"><b>Español</b></a>
</p>

*Cheshmhayash* (چشم‌هایش) is Persian for "the eyes". cheshmhayash watches your [NATS](https://nats.io) clusters, and helps you to repair them, from one binary.

- 📊 **A live dashboard** for servers, accounts, JetStream, topology, health and 15-minute trends.
- 🔌 **Only the client port**: it speaks NATS itself, as the `nats` command does, so the monitoring port (`:8222`) can stay closed.
- 🤖 **An MCP server**, so an AI agent can look at a cluster. It is read-only until you allow more.
- 🧬 **Protobuf in the terminal**: `sub` and `pub` decode and encode messages with schemas that load at run time.
- 🧹 **Safe cleaning** of stale consumers, ghost peers and risky streams, by hand or from a scheduled chat bot.
- 🔔 **Messages** to Slack, Mattermost or Matrix when a stream or a consumer changes.

## 📸 Screenshots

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

## 🚀 Quick start

1. Write a `settings.toml` with your cluster:

   ```toml
   [server]
   host = "0.0.0.0"
   port = 1378

   [[nats]]
   name = "local"
   url = "nats://host.docker.internal:4222"
   user = "admin"
   password = "changeme"
   ```

2. Start the dashboard:

   ```sh
   docker run --rm -p 127.0.0.1:1378:1378 \
     -v "$PWD/settings.toml:/app/settings.toml:ro" \
     ghcr.io/1995parham/cheshmhayash
   ```

3. Open <http://127.0.0.1:1378>.

> [!IMPORTANT]
> Give it the credentials of the **system account**. Without them, NATS doesn't answer the questions about the whole cluster, and the JetStream overview stays empty.

> [!CAUTION]
> The dashboard can change and delete streams. Turn on [authentication](https://1995parham.me/cheshmhayash/guides/auth/) before other people can reach it.

For Kubernetes, there is a Helm chart:

```sh
helm install panel oci://ghcr.io/1995parham/cheshmhayash-chart -f my-values.yaml
```

## 🧰 One binary, many tools

| Command | What it does |
| --- | --- |
| `serve` | The dashboard: the JSON API, the web page and the webhook messages |
| `mcp` | The MCP server for AI agents, over stdio or HTTP |
| `sub`, `pub`, `schema` | Read and send messages, with protobuf |
| `consumer`, `peer`, `stream` | Find and clean up JetStream problems |
| `bot serve` | The chat bot: scheduled scans and signed approvals |

```mermaid
flowchart LR
  B([your browser]) --> S[cheshmhayash serve]
  A([an AI agent]) --> M[cheshmhayash mcp]
  S -->|NATS protocol| N[(your clusters)]
  M -->|NATS protocol| N
  S -->|webhooks| C([your team chat])
  classDef own fill:#0d9488,stroke:#134e4a,color:#fff
  classDef nats fill:#2563eb,stroke:#1e3a8a,color:#fff
  class S,M own
  class N nats
```

## 📚 Read more

- [Getting started](https://1995parham.me/cheshmhayash/getting-started/), [configuration](https://1995parham.me/cheshmhayash/reference/configuration/) and [deployment](https://1995parham.me/cheshmhayash/guides/deploy/)
- [The MCP server](https://1995parham.me/cheshmhayash/guides/mcp/) and [the HTTP API](https://1995parham.me/cheshmhayash/reference/http-api/)
- [docs/operations.md](docs/operations.md): JetStream operations and the chat bot
- [docs/manual.md](docs/manual.md): everything on one page

## 🛠️ Development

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

A `docker-compose.yml` is included for spinning up a local NATS server with monitoring enabled, so the dashboard has something to talk to.

## License

Free and open source **forever**, just like [NATS](https://nats.io), under the [Apache License 2.0](LICENSE). The illustration in the banner was made with an image model.
