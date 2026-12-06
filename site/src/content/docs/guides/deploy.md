---
title: Deploy
description: Run cheshmhayash with Docker or the Helm chart, pick its components, and add the MCP server, the tap, the bot and ingress.
---

## The binary and its components

`cheshmhayash serve` runs three components. Pick them with `--components` (or `CHESHMHAYASH_COMPONENTS`); all three run by default:

| Component | What it is |
| --- | --- |
| `api` | The JSON API and the overview cache. |
| `ui` | The React panel, served from `--static-dir` (default `frontend/dist`). |
| `notify` | Sends JetStream advisories to Slack, Mattermost or Matrix webhooks. |

`/healthz`, `/readyz` and `/metrics` are always served. Without `api`, `/api/*` answers 404. An unknown component name is fatal at start.

```sh
cheshmhayash serve --components api,ui   # no notifier
cheshmhayash serve --components notify   # notifier only
```

Other `serve` flags: `--overview-period` (default `10s`) sets how often the JetStream overview cache refreshes, and `--schemas` adds a schemas file for the tap.

## Docker

The image is `ghcr.io/1995parham/cheshmhayash`, on distroless with a non-root user. It has one binary; the default command is `serve`.

```sh
docker run --rm -p 1378:1378 \
  -v "$PWD/settings.toml:/app/settings.toml:ro" \
  ghcr.io/1995parham/cheshmhayash
```

Releases are signed with cosign (keyless), and the image carries an SBOM and provenance. Before an image is signed, the release workflow scans its digest with Grype and stops on a CRITICAL vulnerability that has a fix; the results go to the repository's code scanning. To check a signature:

```sh
cosign verify ghcr.io/1995parham/cheshmhayash:latest \
  --certificate-identity-regexp '^https://github.com/1995parham/cheshmhayash/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Helm

The chart is `oci://ghcr.io/1995parham/cheshmhayash-chart`. Its version moves with each release; the app version follows the image tag.

```sh
helm install panel oci://ghcr.io/1995parham/cheshmhayash-chart -f my-values.yaml
```

The chart's OCI artifact is cosign-signed in the same way. The chart ships a `values.schema.json`, so a value of the wrong type or an unknown component fails at `helm install` or `helm template`.

### Clusters

Each entry of `clusters` becomes a `[[nats]]` block. `auth` takes exactly one of three shapes:

```yaml
clusters:
  - name: prod
    url: nats://nats.nats.svc.cluster.local:4222
    requestTimeoutMs: 5000
    discoveryTimeoutMs: 1500
    auth:
      # 1. the chart writes a Secret from these values
      # userPassword: { user: admin, password: changeme }

      # 2. env vars from a Secret you own (recommended)
      existingSecret:
        name: nats-sys-creds
        userKey: user
        passwordKey: password

      # 3. a .creds file mounted read-only (for nkeys and JWTs)
      # credsFileSecret: { name: nats-sys-creds, key: sys.creds }
```

### Values you will likely set

| Value | Default | Meaning |
| --- | --- | --- |
| `image.tag` | the chart's `appVersion` | Image tag. |
| `image.digest` | | Pin the image by digest (`sha256:…`); it renders as `repository@digest` and wins over `image.tag`. |
| `replicaCount` | `2` | Dashboard replicas. |
| `components` | `[api, ui, notify]` | Passed as `--components`. |
| `notify` | `[]` | Webhook entries: `provider` (`slack`, `mattermost`, `matrix`), and `url` or `urlSecret`. |
| `schemas.configMap` / `schemas.image` | | Mount a schemas folder from a ConfigMap or an image at `schemas.mountPath` (`/schemas`). |
| `tap.enabled` | `false` | The [live tap](/cheshmhayash/dashboard/tap/), with `allow`, `maxRate`, `maxDurationSeconds`, `maxTaps` and `role`. |
| `auth.*` | off | [Authentication](/cheshmhayash/guides/auth/). |
| `mcp.enabled` | `false` | Add the MCP HTTP server as its own Deployment and Service. |
| `mcp.write` | `false` | Register the destructive MCP tools. |
| `mcp.allowSampling` | `false` | Register `subject_sample`. |
| `bot.enabled` | `false` | Run the [operations bot](/cheshmhayash/guides/bot/). |
| `ingress.*` / `httpProxy.*` | off | A plain Ingress, or a Contour HTTPProxy. Do not turn on both for one host name. |
| `networkPolicy.enabled` | `false` | Allow ingress from chosen selectors, and egress to NATS and DNS only. |
| `autoscaling.enabled` | `false` | An HPA for the dashboard. |
| `extraEnv`, `extraEnvFrom` | `[]` | Extra environment, for example `LOG_LEVEL`. |

The chart rolls the Deployment when the rendered `settings.toml` changes (`restartOnConfigChange`), runs as non-root with a read-only root filesystem, and adds a PodDisruptionBudget.

### Monitoring

The startup and liveness probes call `/healthz`, which answers while the process serves HTTP and never looks at NATS, so a NATS outage does not restart the pod. The readiness probe calls `/readyz`, which answers `503` only while no configured cluster is connected. One cluster down keeps the pod ready, so the other clusters stay on the dashboard; the JSON body names the cluster that is down and the age of each cluster's last overview refresh.

`/metrics` serves Prometheus metrics without a login. Set `serviceMonitor.enabled: true` to have the Prometheus Operator scrape it (add `serviceMonitor.labels` when your Prometheus selects ServiceMonitors by label):

| Metric | Labels | Meaning |
| --- | --- | --- |
| `cheshmhayash_overview_refresh_duration_seconds` | `cluster` | Duration of each overview refresh (histogram). |
| `cheshmhayash_overview_refresh_failures_total` | `cluster` | Overview refreshes that failed. |
| `cheshmhayash_overview_sse_streams_open` | | Open `/overview/stream` connections. |
| `cheshmhayash_tap_open` | | Live taps that are streaming now. |
| `cheshmhayash_notify_sent_total` | `provider` | Notifications a webhook accepted. |
| `cheshmhayash_notify_failed_total` | `provider` | Notifications a webhook refused, or that timed out. |
| `cheshmhayash_notify_dropped_total` | `provider` | Notifications dropped because the provider's queue was full. |
| `cheshmhayash_build_info` | `version` | Always 1. |

The Go runtime and process metrics are there too. The `provider` label is the provider type (`slack`, `mattermost`, `matrix`), so two Slack webhooks share one series.

### MCP over HTTP

```yaml
mcp:
  enabled: true
  port: 8080
  write: false
  allowSampling: false
auth:
  mcpKeys:
    - name: ci-bot
      existingSecret: { name: cheshmhayash-mcp, key: ci-bot }
```

Route `/mcp` and `/.well-known/oauth-protected-resource` to the MCP Service, and the rest to the dashboard. The MCP server's SSE channel sends a keep-alive every 30 seconds, so set the proxy idle timeout above that.

## Notifications

The `notify` component listens to `$JS.EVENT.ADVISORY.>` and to the system-account bridge of the same events on every cluster. It posts stream and consumer create, delete and update, leader elections and lost quorum as chat messages:

```toml
[[notify]]
provider = "slack"          # slack | mattermost | matrix
url = "https://hooks.slack.com/services/T000/B000/XXX"
channel = "#nats-ops"       # optional
username = "cheshmhayash"   # optional
```

Matrix needs a bridge that takes Slack-style webhooks, such as matrix-hookshot. Delivery is best effort: a permission error is logged, not fatal.

Each webhook has its own queue of 256 notifications and sends them one at a time, in order, with a 10-second timeout per send. A slow webhook does not hold up NATS or the other webhooks. When a queue is full, as in an advisory storm, new notifications for that webhook are dropped: `cheshmhayash_notify_dropped_total` counts them, and the log says so at most once every 30 seconds. At shutdown the notifier gives the queued sends up to 5 seconds to finish.
