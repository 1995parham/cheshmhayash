---
title: HTTP API
description: The routes of the cheshmhayash HTTP API, which passes NATS monitoring and JetStream replies through as JSON.
---

The dashboard is a client of this API, and you can call it from scripts too. Replies from NATS pass through as they are, so the JSON is the same as from the server's HTTP monitoring port.

`/healthz`, `/readyz` and `/metrics` are outside `/api/` and need no login, so probes and scrapers work with authentication on. An HTTP request that the client drops also ends its NATS request.

Destructive calls need `?confirm=true`. Without it the server answers `428 Precondition Required`. With [authentication](/cheshmhayash/guides/auth/) on, every `POST`, `PUT`, `PATCH` and `DELETE` under `/api/` needs the admin role.

## Errors

An error has a JSON body `{"message": "…"}`. The status says where the problem is:

| Status | Meaning |
| --- | --- |
| `400` | The request is wrong. A stream, consumer, server or account name in the path is empty or holds a `.`, `*`, `>` or whitespace, so it cannot be one token of a NATS subject. A leading `-` is allowed. |
| `403` | A browser sent a `POST`, `PUT`, `PATCH` or `DELETE` from another origin, or the role does not allow the call. |
| `413` | The body of a stream update is larger than 1 MiB. |
| `502` | NATS answered with an error, or the reply was not JSON. |
| `503` | No NATS server answered the subject: JetStream is off, the login is not in the system account, or the server is gone. |
| `504` | NATS did not answer in `request_timeout_ms`. |

## Browser security

The dashboard and its API share one origin, and the Vite dev server proxies `/api` to the backend, so the API sends no CORS headers. The server refuses a `POST`, `PUT`, `PATCH` or `DELETE` that a browser sends from another origin (it reads `Sec-Fetch-Site` and `Origin`), so a page on another site cannot use a signed-in session. Scripts and `curl` send neither header and are not affected. Every response also carries a `Content-Security-Policy` that allows only same-origin scripts, styles, images and connections, plus `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff` and `Referrer-Policy: strict-origin-when-cross-origin`.

The MCP server (`cheshmhayash mcp --http`) authenticates with bearer tokens, not cookies, so it keeps open CORS for browser-based MCP clients.

## Servers and accounts

| Method | Path | Notes |
| --- | --- | --- |
| `GET` | `/healthz` | Liveness. Always `204`; it does not look at NATS. |
| `GET` | `/readyz` | Readiness. Per cluster: whether its NATS connection is up, and the age and error of its last overview refresh. `503` only when no cluster is connected. |
| `GET` | `/metrics` | Prometheus metrics. See [Monitoring](/cheshmhayash/guides/deploy/#monitoring). |
| `GET` | `/api/version` | The build version. |
| `GET` | `/api/admin/clusters` | The configured cluster names. |
| `GET` | `/api/admin/clusters/{c}/servers` | `$SYS.REQ.SERVER.PING` discovery. |
| `GET` | `/api/admin/clusters/{c}/servers/{endpoint}` | PING with an endpoint, for example `VARZ`, from every server. |
| `GET` | `/api/admin/clusters/{c}/servers/{id}/{endpoint}` | One server's endpoint. |
| `GET` | `/api/admin/clusters/{c}/accounts/{account}/{endpoint}` | An account-scoped endpoint. |
| `POST` | `/api/admin/clusters/{c}/servers/{id}/actions/reload` | Reload the server's config. |
| `POST` | `/api/admin/clusters/{c}/servers/{id}/actions/lame-duck` | Drain the server. |
| `POST` | `/api/admin/clusters/{c}/servers/{id}/actions/kick` | Body: `{"cid": N}`. |

Server endpoints: `VARZ`, `CONNZ`, `ROUTEZ`, `GATEWAYZ`, `LEAFZ`, `SUBSZ`, `JSZ`, `ACCOUNTZ`, `HEALTHZ`, `STATSZ`. Account endpoints: `CONNZ`, `LEAFZ`, `SUBSZ`, `JSZ`, `INFO`.

## JetStream

| Method | Path | Notes |
| --- | --- | --- |
| `GET` | `/api/jsm/clusters/{c}/overview` | The cluster-wide overview from the cache. `?live=true` skips the cache. |
| `GET` | `/api/jsm/clusters/{c}/overview/stream` | Server-Sent Events: one frame per cache refresh, and a heartbeat every 20 seconds. |
| `GET` | `/api/jsm/clusters/{c}/health` | [Health](/cheshmhayash/dashboard/health/) findings. `?min_idle=24h&min_pending=1&live=true`. |
| `GET` | `/api/jsm/clusters/{c}/history` | [Trends](/cheshmhayash/dashboard/trends/) over the last 15 minutes: how complete the data is, cluster totals, and the five consumer backlogs that grow fastest. |
| `GET` | `/api/jsm/clusters/{c}/history/servers` | JetStream API totals and request rates of each server. |
| `GET` | `/api/jsm/clusters/{c}/history/streams/{s}?account=A` | Messages and bytes of one stream over time. |
| `GET` | `/api/jsm/clusters/{c}/history/consumers/{con}?account=A&stream=S` | Pending and ack-pending of one consumer over time, and its growth rate. |
| `GET` | `/api/jsm/clusters/{c}/streams?offset=N` | List streams, a page at a time. |
| `GET` | `/api/jsm/clusters/{c}/streams/{s}` | Stream info. |
| `PUT` | `/api/jsm/clusters/{c}/streams/{s}` | Update with a full `StreamConfig`. |
| `POST` | `/api/jsm/clusters/{c}/streams/{s}/purge?confirm=true` | Remove all messages. |
| `DELETE` | `/api/jsm/clusters/{c}/streams/{s}?confirm=true` | Delete the stream. |
| `POST` | `/api/jsm/clusters/{c}/actions/meta-stepdown?confirm=true` | New meta leader. |
| `POST` | `/api/jsm/clusters/{c}/streams/{s}/actions/stepdown?confirm=true` | New stream leader. |
| `GET` | `/api/jsm/clusters/{c}/streams/{s}/consumers?offset=N` | List consumers. |
| `GET` | `/api/jsm/clusters/{c}/streams/{s}/consumers/{con}` | Consumer info. |
| `DELETE` | `/api/jsm/clusters/{c}/streams/{s}/consumers/{con}?confirm=true` | Delete the consumer. A consumer with the metadata `cheshmhayash.io/managed` is refused with `409 Conflict` and the reason (see [protected consumers](/cheshmhayash/cli/consumer/#protected-consumers)). |
| `POST` | `/api/jsm/clusters/{c}/streams/{s}/consumers/{con}/actions/stepdown?confirm=true` | New consumer leader. |

The four `/history` routes answer `503` when `[history] enabled = false`, and the two detail routes answer `404` for a resource that has no samples in the window.

## Tap

Only when `[tap] enabled = true`.

| Method | Path | Notes |
| --- | --- | --- |
| `GET` | `/api/tap/config` | The tap limits. |
| `GET` | `/api/tap/clusters/{c}/stream?subject=&type=` | Server-Sent Events: `message`, `stats` and `end`. |

## Auth

| Method | Path | Notes |
| --- | --- | --- |
| `GET` | `/api/auth/login` | Redirect to the identity provider (`oidc` mode). |
| `GET` | `/api/auth/callback` | The OIDC redirect target. |
| `POST` | `/api/auth/logout` | Clear the session cookie. |
| `GET` | `/api/auth/me` | The identity and role: 200, 401, or 404 when auth is off. |

## Example

```sh
curl -s http://127.0.0.1:1378/api/jsm/clusters/prod/health?min_idle=6h | jq '.summary'
```
