---
title: Tap
description: The Tap tab streams the live messages of a NATS subject, decoded with protobuf schemas, with rate and time limits.
---

The Tap tab shows the messages of a subject as they arrive, decoded with the same chain as [`sub`](/cheshmhayash/cli/pub-sub/): protobuf by the schemas, then JSON, text, a schemaless protobuf dump, or base64. It uses core NATS and creates no JetStream consumer, so it is safe on production streams.

[Open the Tap tab in the demo](/cheshmhayash/demo/#tap). The demo has no live cluster, so it plays made-up sample messages on a few `orders`, `payments` and `courier` subjects.

## Using the tab

1. Type a subject. Wildcards work: `orders.>` or `payments.*.created`.
2. Pick the account to subscribe in: the cluster's own login (the tab names its account), or one of the cluster's tap accounts.
3. Optionally type a protobuf type (`shop:shop.v1.OrderCreated`) to force it for every message.
4. Click **Start**. Messages appear at the top, with subject, size, format and the decoded body.
5. Use **Pause** to stop adding messages, **Clear** to empty the list, and the filter box to search what is shown.

The status line counts messages received, shown, skipped (over the rate limit) and dropped.

## Turn it on

The tap shows message content, so it is off by default, and every tap is logged:

```toml
[tap]
enabled = true
allow = ["orders.>", "payments.*.created"]  # a tap must stay inside one of these
max_rate = 20                # messages per second per browser; the rest are counted as skipped
max_duration_seconds = 600   # a tap closes after this long
max_taps = 10                # concurrent taps per dashboard process
role = "admin"               # with auth on: "admin" (default) or "readonly"
```

## Accounts

A subscription sees only the messages of the account its login is in. The cluster's own login is usually a user of the system account, which the dashboard needs for `$SYS` requests, and the system account carries no application messages: a tap with it stays live and shows nothing. Give the cluster entry a tap account for each application account you want to tap:

```toml
[[nats]]
name = "prod"
url = "nats://nats-1.example.com:4222"
user = "admin"                # system account
password = "changeme"

[[nats.tap_accounts]]
name = "apps"                 # the name the Tap tab shows
user = "tap"                  # a user of the application account
password = "..."              # or creds_file; no credentials means an anonymous login
```

The dashboard connects with a tap account on the first tap that uses it. The password can come from `CHESHMHAYASH__NATS__0__TAP_ACCOUNTS__0__PASSWORD`. In the Helm chart, a cluster takes `tapAccounts`, each with an `existingSecret`, and the tap settings are under `tap.*`.

If a tap is refused (outside `allow`, too many taps, wrong role, unknown account), the panel shows the reason.
