---
title: Trends
description: "The Trends tab charts the last 15 minutes of the cluster: which consumer backlogs grow, how stream storage moves and how busy each server is."
---

The Trends tab shows how the cluster changed over the last 15 minutes. It reads the same overview snapshots that the other tabs use, so it sends no extra requests to NATS.

[Open the Trends tab in the demo](/cheshmhayash/demo/#trends).

## What it shows

- **Fastest-growing pending backlogs**: the five consumers whose backlog grows fastest. The backlog is `num_pending` plus `num_ack_pending`: messages not yet delivered and messages delivered but not acknowledged. The rate comes from a straight-line fit over the consumer's samples.
- **Consumer detail**: a chart of pending and ack-pending for the selected consumer. Click a row, or its **detail** button, to select it.
- **Stream storage**: a chart of the bytes stored in one stream. Pick the stream from the list.
- **Server activity**: the JetStream API request rate of each server.

Each chart has a **data table** with the same numbers for screen readers. A dashed vertical line marks a point where the resource was deleted and created again, and the row gets a `reset` label. The trend before and after that point is not joined.

A consumer is ranked only once it has at least 30 seconds of samples. A consumer whose backlog stays flat is not ranked.

## How complete the data is

A banner above the charts says how much of the window the dashboard actually saw. It shows the number of samples against the number expected, and warns about failed refreshes, refreshes where a server did not answer in time, gaps, and series the dashboard had to drop to stay within its memory limit. A chart never shows a missing sample as zero.

The history lives in memory. After a restart the tab says it is collecting data and the window fills up over 15 minutes. A deleted consumer or stream disappears from the tab at the next complete refresh.

The JSZ overview does not include NATS traffic or the number of connections, so the tab cannot chart them. It shows JetStream API activity instead.

## Settings

The history is on by default. These settings are in `settings.toml`:

```toml
[history]
enabled = true
window_seconds = 900
max_samples_per_series = 720
max_series_per_cluster = 1500
max_series_total = 6000
```

`enabled = false` stops the recording and makes the four `/history` routes answer `503`. The same switch is `CHESHMHAYASH__HISTORY__ENABLED=false`. The two limits on series apply to streams and consumers. The per-server series and the cluster totals are always kept.
