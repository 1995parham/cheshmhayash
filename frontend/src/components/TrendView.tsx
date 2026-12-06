import clsx from "clsx";
import { TrendingUp } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { type ApiError, api } from "../api";
import { bytes, duration, num } from "../fmt";
import { useOverviewStream } from "../hooks/useOverviewStream";
import type {
  ConsumerHistoryReport,
  HistoryCoverage,
  HistoryGrowth,
  HistoryReport,
  ServerHistoryEntry,
  ServersHistoryReport,
  StreamHistoryReport,
} from "../types";
import { LineChart } from "./LineChart";

interface Props {
  cluster: string;
  refreshKey: number;
}

// The backend reads bounded in-memory history here, so polling costs no
// NATS traffic — same rationale as the health view.
const POLL_MS = 15_000;

const PENDING_COLOR = "#6ea8fe";
const ACK_COLOR = "#f3b760";

// A detail fetched for one consumer or stream, keyed by what it is for, so
// a response for an earlier pick is never shown under a later one.
type Fetched<T> = { key: string; data: T } | { key: string; error: string };

// rate formats a signed per-minute rate.
const rate = (v: number) => `${v >= 0 ? "+" : ""}${v.toFixed(1)}/min`;

// TrendView charts the bounded 15-minute overview history: the top
// consumers by backlog growth (with pending vs ack-pending detail),
// stream storage trends and per-server API activity. Cluster context and
// data freshness stay visible in the coverage banner, and incomplete
// coverage is stated instead of being drawn as flat data.
export function TrendView({ cluster, refreshKey }: Props) {
  const { overview } = useOverviewStream(cluster, refreshKey);
  const [report, setReport] = useState<HistoryReport | null>(null);
  const [servers, setServers] = useState<ServersHistoryReport | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [disabled, setDisabled] = useState(false);
  const [loading, setLoading] = useState(true);

  const [pickedId, setPickedId] = useState<string | null>(null);
  const [wantScroll, setWantScroll] = useState(false);
  const detailRef = useRef<HTMLDivElement | null>(null);
  const [detail, setDetail] = useState<Fetched<ConsumerHistoryReport> | null>(null);
  const [streamPick, setStreamPick] = useState<{ account: string; stream: string } | null>(null);
  const [streamDetail, setStreamDetail] = useState<Fetched<StreamHistoryReport> | null>(null);

  // The cluster on screen. A poll that was started for another cluster
  // resolves after a switch, and must not show its data under this one.
  const shown = useRef(cluster);
  shown.current = cluster;

  const load = useCallback(() => {
    setLoading(true);
    Promise.all([api.jsHistory(cluster), api.jsHistoryServers(cluster)])
      .then(([rep, srv]) => {
        if (shown.current !== cluster) return;
        setReport(rep);
        setServers(srv);
        setErr(null);
        setDisabled(false);
      })
      .catch((e: ApiError) => {
        if (shown.current !== cluster) return;
        if (e.status === 503) {
          setDisabled(true);
          setErr(null);
        } else {
          setErr(e.message);
        }
      })
      .finally(() => shown.current === cluster && setLoading(false));
  }, [cluster]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: refreshKey is the manual refresh trigger.
  useEffect(() => {
    load();
    const t = window.setInterval(load, POLL_MS);
    return () => window.clearInterval(t);
  }, [load, refreshKey]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: cluster is an intentional reset trigger.
  useEffect(() => {
    setReport(null);
    setServers(null);
    setPickedId(null);
    setDetail(null);
    setStreamPick(null);
    setStreamDetail(null);
  }, [cluster]);

  // The active row: the user's pick by identity, else the top row so the
  // trend detail is visible without a click. Identity comparison keeps
  // the selection stable across report refreshes.
  const growth = report?.top_pending_growth ?? [];
  const idOf = (g: HistoryGrowth) => `${g.account}/${g.stream}/${g.consumer}`;
  const active =
    growth.find((g) => idOf(g) === pickedId) ?? (pickedId === null ? (growth[0] ?? null) : null);
  const activeKey = active ? idOf(active) : null;

  // Load the active consumer's pending vs ack-pending trend; refetched
  // with every report so the detail tracks the same window.
  const activeAccount = active?.account ?? null;
  const activeStream = active?.stream ?? null;
  const activeConsumer = active?.consumer ?? null;
  useEffect(() => {
    if (!activeAccount || !activeStream || !activeConsumer || !report) {
      setDetail(null);
      return;
    }
    const key = `${cluster}\u0000${activeAccount}\u0000${activeStream}\u0000${activeConsumer}`;
    let cancelled = false;
    api
      .jsHistoryConsumer(cluster, activeAccount, activeStream, activeConsumer)
      .then((data) => !cancelled && setDetail({ key, data }))
      .catch((e: ApiError) => !cancelled && setDetail({ key, error: e.message }));
    return () => {
      cancelled = true;
    };
  }, [cluster, activeAccount, activeStream, activeConsumer, report]);
  const detailKey = active
    ? `${cluster}\u0000${active.account}\u0000${active.stream}\u0000${active.consumer}`
    : null;

  // A deliberate click on "detail" brings the panel into view — the
  // table can be taller than the viewport, and a change below the fold
  // reads as "nothing happened".
  useEffect(() => {
    if (wantScroll && activeKey) {
      detailRef.current?.scrollIntoView({ behavior: "smooth", block: "nearest" });
      setWantScroll(false);
    }
  }, [wantScroll, activeKey]);

  // Load the picked stream's storage trend; refetched with every report
  // so the chart tracks the same window as the rest of the tab.
  const streamKey = streamPick
    ? `${cluster}\u0000${streamPick.account}\u0000${streamPick.stream}`
    : null;
  // biome-ignore lint/correctness/useExhaustiveDependencies: report is the poll trigger.
  useEffect(() => {
    if (!streamPick || !streamKey) {
      setStreamDetail(null);
      return;
    }
    const key = streamKey;
    let cancelled = false;
    api
      .jsHistoryStream(cluster, streamPick.account, streamPick.stream)
      .then((data) => !cancelled && setStreamDetail({ key, data }))
      .catch((e: ApiError) => !cancelled && setStreamDetail({ key, error: e.message }));
    return () => {
      cancelled = true;
    };
  }, [cluster, streamPick, streamKey, report]);

  const streamOptions = useMemo(() => {
    const out: { account: string; stream: string; label: string }[] = [];
    for (const a of overview?.accountList ?? []) {
      for (const s of a.streams) {
        out.push({ account: a.name, stream: s.name, label: `${a.name}/${s.name}` });
      }
    }
    return out.sort((x, y) => (x.label < y.label ? -1 : 1));
  }, [overview]);
  const streamIndex = streamPick
    ? streamOptions.findIndex(
        (o) => o.account === streamPick.account && o.stream === streamPick.stream,
      )
    : -1;
  const shownStream = streamDetail && streamDetail.key === streamKey ? streamDetail : null;

  if (disabled) {
    return (
      <div className="empty">
        trend history is disabled on this server (the operator can set{" "}
        <code>history.enabled = true</code>)
      </div>
    );
  }
  if (err) return <div className="empty">trend history failed: {err}</div>;
  if (!report) return <div className="spinner">collecting trend data…</div>;

  return (
    <section>
      <CoverageBanner
        cluster={cluster}
        coverage={report.coverage}
        windowSeconds={report.window_seconds}
        loading={loading}
      />

      <h4 style={{ margin: "18px 0 6px", display: "flex", alignItems: "center", gap: 8 }}>
        <TrendingUp size={14} /> Fastest-growing pending backlogs
        <span className="muted">(last {Math.round(report.window_seconds / 60)} min)</span>
      </h4>
      <p className="muted" style={{ marginTop: 0 }}>
        Backlog = pending + ack-pending. Growth is the least-squares slope over each consumer&apos;s
        observed samples; recreated consumers are ranked on their latest incarnation only.
      </p>
      {growth.length === 0 ? (
        <div className="muted" style={{ padding: "8px 0" }}>
          no consumer backlog is growing in this window
        </div>
      ) : (
        <div className="table-scroll">
          <table className="trend-table">
            <thead>
              <tr>
                <th>#</th>
                <th>consumer</th>
                <th>backlog/min</th>
                <th>pending</th>
                <th>ack-pending</th>
                <th>observed</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {growth.map((g, i) => (
                <tr
                  key={`${g.account}/${g.stream}/${g.consumer}`}
                  className={clsx(activeKey === idOf(g) && "selected")}
                  onClick={() => {
                    setPickedId(idOf(g));
                    setWantScroll(true);
                  }}
                >
                  <td>{i + 1}</td>
                  <td className="mono">
                    {g.account}/{g.stream} → {g.consumer}
                    {g.reset ? (
                      <span className="role-badge" title="recreated during this window">
                        reset
                      </span>
                    ) : null}
                  </td>
                  <td title="backlog growth per minute (pending + ack-pending)">
                    {rate(g.backlog_per_min)}
                  </td>
                  <td>{num(g.pending)}</td>
                  <td>{num(g.ack_pending)}</td>
                  <td className="muted">{duration(g.observed_seconds * 1e9)}</td>
                  <td>
                    <button
                      className="link-btn"
                      onClick={() => {
                        setPickedId(idOf(g));
                        setWantScroll(true);
                      }}
                    >
                      detail
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      <div ref={detailRef}>
        {active ? (
          <ConsumerDetail
            cluster={cluster}
            growth={active}
            detail={detail && detail.key === detailKey ? detail : null}
          />
        ) : null}
      </div>

      <h4 style={{ margin: "22px 0 6px" }}>Stream storage trend</h4>
      {streamOptions.length > 0 ? (
        <div className="row-toolbar">
          <select
            className="select-pill"
            value={streamIndex >= 0 ? String(streamIndex) : ""}
            onChange={(e) => {
              const o = e.target.value === "" ? undefined : streamOptions[Number(e.target.value)];
              setStreamPick(o ? { account: o.account, stream: o.stream } : null);
            }}
          >
            <option value="">pick a stream…</option>
            {streamOptions.map((o, i) => (
              <option key={o.label} value={String(i)}>
                {o.label}
              </option>
            ))}
          </select>
        </div>
      ) : (
        <div className="muted">no streams in the live overview</div>
      )}
      {shownStream && "error" in shownStream ? (
        <div className="muted">storage trend unavailable: {shownStream.error}</div>
      ) : shownStream ? (
        <LineChart
          title={`${shownStream.data.account}/${shownStream.data.stream} — storage`}
          series={[
            {
              label: "bytes",
              color: "#7cdcb6",
              points: shownStream.data.storage.points.map((p): [number, number] => [p[0], p[2]]),
            },
          ]}
          resets={shownStream.data.storage.resets}
          formatY={bytes}
          emptyText="no samples for this stream in the window yet"
        />
      ) : streamPick ? (
        <div className="spinner">loading storage trend…</div>
      ) : null}

      <h4 style={{ margin: "22px 0 6px" }}>Server activity</h4>
      {servers && servers.servers.length > 0 ? (
        <>
          <ServerRows entries={servers.servers} />
          <p className="muted" style={{ marginTop: 8 }}>
            {servers.servers[0]?.traffic.reason ?? ""}
          </p>
        </>
      ) : (
        <div className="muted">no server samples in this window yet</div>
      )}
    </section>
  );
}

// ---------- coverage / freshness ----------------------------------------

function CoverageBanner({
  cluster,
  coverage,
  windowSeconds,
  loading,
}: {
  cluster: string;
  coverage: HistoryCoverage;
  windowSeconds: number;
  loading: boolean;
}) {
  const mins = Math.round(windowSeconds / 60);
  return (
    <div className={clsx("trend-coverage", !coverage.complete && "incomplete")}>
      <span className="mono">
        {cluster} · {mins}-minute window
      </span>
      <span>
        {coverage.samples}/{coverage.samples_expected} samples
      </span>
      {coverage.from ? (
        <span className="muted">
          observed {new Date(coverage.from).toLocaleTimeString()} –{" "}
          {coverage.to ? new Date(coverage.to).toLocaleTimeString() : "…"}
        </span>
      ) : (
        <span className="muted">collecting…</span>
      )}
      {coverage.partial_samples > 0 ? <span>warning: partial samples</span> : null}
      {coverage.error_samples > 0 ? <span>warning: failed refreshes</span> : null}
      {coverage.gaps > 0 ? <span>warning: gaps</span> : null}
      {coverage.evicted_series > 0 ? <span>warning: series evicted</span> : null}
      {coverage.notes?.map((n) => (
        <span key={n} className="muted" title={n}>
          {n}
        </span>
      ))}
      {loading ? <span className="muted">refreshing…</span> : null}
    </div>
  );
}

// ---------- consumer detail ---------------------------------------------

function ConsumerDetail({
  cluster,
  growth,
  detail,
}: {
  cluster: string;
  growth: HistoryGrowth;
  detail: Fetched<ConsumerHistoryReport> | null;
}) {
  return (
    <div className="trend-detail">
      <h5 className="mono">
        {growth.account}/{growth.stream} → {growth.consumer}
      </h5>
      <p className="muted" style={{ margin: "2px 0 8px" }}>
        pending {rate(growth.pending_per_min)} · ack-pending {rate(growth.ack_pending_per_min)} ·
        observed {duration(growth.observed_seconds * 1e9)} on {growth.points} samples · cluster{" "}
        {cluster}
      </p>
      {detail && "error" in detail ? (
        <div className="muted">trend unavailable: {detail.error}</div>
      ) : detail ? (
        <LineChart
          title="pending vs ack-pending"
          series={[
            {
              label: "pending",
              color: PENDING_COLOR,
              points: detail.data.backlog.points.map((p): [number, number] => [p[0], p[1]]),
            },
            {
              label: "ack-pending",
              color: ACK_COLOR,
              dashed: true,
              points: detail.data.backlog.points.map((p): [number, number] => [p[0], p[2]]),
            },
          ]}
          resets={detail.data.backlog.resets}
          formatY={(v) => num(v)}
          emptyText="no samples for this consumer in the window yet"
        />
      ) : (
        <div className="spinner">loading trend…</div>
      )}
    </div>
  );
}

// ---------- server rows -------------------------------------------------

function ServerRows({ entries }: { entries: ServerHistoryEntry[] }) {
  return (
    <div className="table-scroll">
      <table className="trend-table">
        <thead>
          <tr>
            <th>server</th>
            <th>JS API requests/s</th>
            <th>traffic / connections</th>
          </tr>
        </thead>
        <tbody>
          {entries.map((s) => {
            const rate = s.api_rate.points[s.api_rate.points.length - 1]?.[1];
            return (
              <tr key={s.server}>
                <td className="mono">{s.server}</td>
                <td>
                  {rate == null ? (
                    "—"
                  ) : (
                    <span title="JetStream API request rate, from the same overview snapshots">
                      {rate.toFixed(2)}/s now
                    </span>
                  )}
                </td>
                <td className="muted">
                  {s.traffic.available ? "available" : "not in overview snapshots"}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
