import clsx from "clsx";
import { CircleDot, Crown, Filter, Minus } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { api } from "../api";
import { num } from "../fmt";
import { useOverviewStream } from "../hooks/useOverviewStream";
import { useCanWrite } from "../state/access";
import { useToast } from "../state/toast";
import type { AggregatedConsumer, AggregatedOverview, AggregatedStream } from "../types";
import { useConfirm } from "./ConfirmDialog";
import { StreamStatus } from "./StreamStatus";
import { type GraphRaftGroup, TopologyGraph } from "./TopologyGraph";

interface Props {
  cluster: string;
  refreshKey: number;
}

// What each cell in the heatmap means.
type Role = "leader" | "follower" | "stale" | "absent";

interface RaftRow {
  id: string; // unique row identity: the full account, stream and consumer names
  group: string; // raft_group identifier (if known)
  label: string; // human label rendered in the first column (may be shortened)
  account?: string; // for grouping/filter
  stream?: string; // for grouping/filter
  leader?: string; // server name of leader
  members: Map<string, { current: boolean }>; // member server → freshness
}

interface ServerStats {
  name: string;
  metaLeader: boolean;
  metaFollower: boolean;
  streamLeader: number;
  streamFollower: number;
  consumerLeader: number;
  consumerFollower: number;
}

// Selection is a persistent (click) highlight: one raft row by id, or
// one server. Selecting a row highlights its leader and replicas; a
// server highlights every stream that depends on it.
type Selection = { kind: "row"; id: string } | { kind: "server"; name: string } | null;

export function TopologyView({ cluster, refreshKey }: Props) {
  const { overview, status, lastError, lastUpdate } = useOverviewStream(cluster, refreshKey);
  const [accountFilter, setAccountFilter] = useState<string>("");
  const [showConsumers, setShowConsumers] = useState(false);
  const [selection, setSelection] = useState<Selection>(null);

  // A selection belongs to one cluster's topology.
  // biome-ignore lint/correctness/useExhaustiveDependencies: cluster is an intentional reset trigger.
  useEffect(() => setSelection(null), [cluster]);

  // Derive the server ordering from the overview itself.
  const servers = useMemo<string[]>(() => {
    if (!overview) return [];
    const set = new Set<string>();
    for (const a of overview.accountList) {
      for (const s of a.streams) {
        if (s.cluster?.leader) set.add(s.cluster.leader);
        for (const r of s.cluster?.replicas ?? []) set.add(r.name);
      }
    }
    if (overview.meta?.leader) set.add(overview.meta.leader);
    return [...set].sort();
  }, [overview]);

  const topology = useMemo(() => buildTopology(overview, servers), [overview, servers]);

  if (!overview || !topology) {
    if (status === "error" || status === "closed") {
      return <div className="empty">overview failed: {lastError ?? status}</div>;
    }
    return <div className="spinner">building topology…</div>;
  }

  const filteredStreams = accountFilter
    ? topology.streamRows.filter((r) => r.account === accountFilter)
    : topology.streamRows;
  const filteredConsumers = accountFilter
    ? topology.consumerRows.filter((r) => r.account === accountFilter)
    : topology.consumerRows;

  const accounts = overview.accountList.map((a) => a.name);

  // Flatten the matrix rows into the graph's GraphRaftGroup shape.
  const graphGroups: GraphRaftGroup[] = [
    {
      id: topology.metaRow.id,
      kind: "meta",
      leader: topology.metaRow.leader,
      members: Array.from(topology.metaRow.members.keys()),
      label: topology.metaRow.label,
    },
    ...filteredStreams.map<GraphRaftGroup>((r) => ({
      id: r.id,
      kind: "stream",
      leader: r.leader,
      members: Array.from(r.members.keys()),
      label: r.label,
    })),
    ...filteredConsumers.map<GraphRaftGroup>((r) => ({
      id: r.id,
      kind: "consumer",
      leader: r.leader,
      members: Array.from(r.members.keys()),
      label: r.label,
    })),
  ];

  return (
    <section>
      <div className="row-toolbar">
        <span className="muted">
          {topology.servers.length} servers · meta cluster size {overview.meta?.cluster_size ?? "?"}{" "}
          · {filteredStreams.length} stream raft groups · {filteredConsumers.length} consumer raft
          groups
        </span>
        {accounts.length > 1 ? (
          <span style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
            <Filter size={12} className="muted" />
            <select
              value={accountFilter}
              onChange={(e) => {
                setAccountFilter(e.target.value);
                setSelection(null);
              }}
            >
              <option value="">all accounts</option>
              {accounts.map((a) => (
                <option key={a} value={a}>
                  {a}
                </option>
              ))}
            </select>
          </span>
        ) : null}
        <StreamStatus status={status} lastUpdate={lastUpdate} lastError={lastError} />
      </div>

      <SelectionHint
        selection={selection}
        rows={[topology.metaRow, ...topology.streamRows, ...topology.consumerRows]}
        streamRows={topology.streamRows}
        consumerRows={topology.consumerRows}
        onClear={() => setSelection(null)}
      />

      <TopologyGraph
        servers={topology.servers}
        groups={graphGroups}
        metaLeader={overview.meta?.leader}
        selectedServer={selection?.kind === "server" ? selection.name : null}
        selectedGroup={selection?.kind === "row" ? selection.id : null}
        onSelectServer={(name) => setSelection(name ? { kind: "server", name } : null)}
        onSelectGroup={(id) => setSelection(id ? { kind: "row", id } : null)}
      />

      <DistributionChart stats={topology.serverStats} servers={topology.servers} />

      <h4
        style={{
          margin: "20px 0 6px",
          display: "flex",
          alignItems: "center",
          gap: 8,
        }}
      >
        Meta raft
        <MetaStepdownButton cluster={cluster} leader={overview.meta?.leader} />
      </h4>
      <p className="muted" style={{ marginTop: 0 }}>
        One Raft group per cluster, owned by <code>$SYS</code>. Manages stream/consumer placement
        decisions. Leader: <b className="mono">{overview.meta?.leader ?? "—"}</b>.
      </p>
      <Heatmap
        servers={topology.servers}
        rows={[topology.metaRow]}
        selection={selection}
        onSelectRow={(id) =>
          setSelection((s) => (s?.kind === "row" && s.id === id ? null : { kind: "row", id }))
        }
        onSelectServer={(name) =>
          setSelection((s) =>
            s?.kind === "server" && s.name === name ? null : { kind: "server", name },
          )
        }
      />

      <h4 style={{ margin: "20px 0 6px" }}>
        Stream raft groups <span className="muted">({filteredStreams.length})</span>
      </h4>
      <p className="muted" style={{ marginTop: 0 }}>
        One Raft group per replicated stream. Leader receives writes; followers track.
      </p>
      <Heatmap
        servers={topology.servers}
        rows={filteredStreams}
        selection={selection}
        onSelectRow={(id) =>
          setSelection((s) => (s?.kind === "row" && s.id === id ? null : { kind: "row", id }))
        }
        onSelectServer={(name) =>
          setSelection((s) =>
            s?.kind === "server" && s.name === name ? null : { kind: "server", name },
          )
        }
      />

      <h4 style={{ margin: "20px 0 6px" }}>
        Consumer raft groups <span className="muted">({filteredConsumers.length})</span>
      </h4>
      <p className="muted" style={{ marginTop: 0 }}>
        Replicated consumers run their own Raft group co-located with their parent stream's peers.{" "}
        {filteredConsumers.length > 30 && !showConsumers ? (
          <button className="link-btn" onClick={() => setShowConsumers(true)}>
            show all {filteredConsumers.length}
          </button>
        ) : null}
      </p>
      <Heatmap
        servers={topology.servers}
        rows={showConsumers ? filteredConsumers : filteredConsumers.slice(0, 30)}
        selection={selection}
        onSelectRow={(id) =>
          setSelection((s) => (s?.kind === "row" && s.id === id ? null : { kind: "row", id }))
        }
        onSelectServer={(name) =>
          setSelection((s) =>
            s?.kind === "server" && s.name === name ? null : { kind: "server", name },
          )
        }
      />
      {!showConsumers && filteredConsumers.length > 30 ? (
        <div className="muted" style={{ textAlign: "center", padding: "10px 0" }}>
          showing first 30 of {filteredConsumers.length} —{" "}
          <button className="link-btn" onClick={() => setShowConsumers(true)}>
            show all
          </button>
        </div>
      ) : null}
    </section>
  );
}

// ---------- topology construction ---------------------------------------

function buildTopology(
  overview: AggregatedOverview | null,
  serverOrder: string[],
): {
  servers: string[];
  metaRow: RaftRow;
  streamRows: RaftRow[];
  consumerRows: RaftRow[];
  serverStats: ServerStats[];
} | null {
  if (!overview) return null;

  // Anchor the server list. Use the order from the overview replies but
  // fall back to gathering names from stream/consumer cluster info if none
  // were provided (defensive).
  const fromMembers = new Set<string>();
  for (const a of overview.accountList) {
    for (const s of a.streams) {
      for (const r of s.cluster?.replicas ?? []) fromMembers.add(r.name);
      if (s.cluster?.leader) fromMembers.add(s.cluster.leader);
      for (const c of s.consumers) {
        if (c.cluster?.leader) fromMembers.add(c.cluster.leader);
        for (const r of c.cluster?.replicas ?? []) fromMembers.add(r.name);
      }
    }
  }
  const allServers =
    serverOrder.length > 0
      ? Array.from(new Set([...serverOrder, ...fromMembers])).sort()
      : [...fromMembers].sort();

  // Meta row — every server is a peer; the meta leader is known.
  const metaLeader = overview.meta?.leader;
  const metaMembers = new Map<string, { current: boolean }>();
  for (const s of allServers) metaMembers.set(s, { current: true });
  const metaRow: RaftRow = {
    id: "meta",
    group: "_meta_",
    label: "meta (_meta_)",
    leader: metaLeader,
    members: metaMembers,
  };

  // Stream + consumer rows.
  const streamRows: RaftRow[] = [];
  const consumerRows: RaftRow[] = [];
  for (const a of overview.accountList) {
    for (const s of a.streams) {
      const sMembers = membersOf(s);
      streamRows.push({
        id: `s/${a.name}/${s.name}`,
        group: s.cluster?.raft_group ?? s.name,
        label: `${a.name}/${s.name}`,
        account: a.name,
        stream: s.name,
        leader: s.cluster?.leader,
        members: sMembers,
      });
      for (const c of s.consumers) {
        const consumer = c.config?.durable_name ?? c.config?.name ?? c.name ?? "";
        consumerRows.push({
          id: `c/${a.name}/${s.name}/${consumer}`,
          group: c.name ?? "?",
          label: `${a.name}/${s.name} → ${shorten(consumer)}`,
          account: a.name,
          stream: s.name,
          leader: c.cluster?.leader,
          // Consumers inherit the stream's replica set when their own
          // is not enumerated (server-side optimization).
          members:
            (c.cluster?.replicas ?? []).length > 0
              ? new Map(
                  (c.cluster?.replicas ?? []).map((r) => [r.name, { current: r.current }] as const),
                )
              : sMembers,
        });
      }
    }
  }

  // Sort: stream rows alphabetically by account then stream.
  streamRows.sort((a, b) => (a.label < b.label ? -1 : a.label > b.label ? 1 : 0));
  consumerRows.sort((a, b) => (a.label < b.label ? -1 : a.label > b.label ? 1 : 0));

  // Per-server statistics for the distribution chart.
  const serverStats: ServerStats[] = allServers.map((name) => ({
    name,
    metaLeader: metaLeader === name,
    metaFollower: metaLeader !== name,
    streamLeader: 0,
    streamFollower: 0,
    consumerLeader: 0,
    consumerFollower: 0,
  }));
  const statByName = new Map(serverStats.map((s) => [s.name, s]));
  for (const r of streamRows) {
    for (const member of r.members.keys()) {
      const st = statByName.get(member);
      if (!st) continue;
      if (member === r.leader) st.streamLeader++;
      else st.streamFollower++;
    }
  }
  for (const r of consumerRows) {
    for (const member of r.members.keys()) {
      const st = statByName.get(member);
      if (!st) continue;
      if (member === r.leader) st.consumerLeader++;
      else st.consumerFollower++;
    }
  }

  return {
    servers: allServers,
    metaRow,
    streamRows,
    consumerRows,
    serverStats,
  };
}

function membersOf(s: AggregatedStream): Map<string, { current: boolean }> {
  const out = new Map<string, { current: boolean }>();
  for (const r of s.cluster?.replicas ?? []) out.set(r.name, { current: r.current });
  if (s.cluster?.leader && !out.has(s.cluster.leader)) {
    // Leader is sometimes implicit (not echoed in replicas[]). Add it as
    // current.
    out.set(s.cluster.leader, { current: true });
  }
  return out;
}

function roleOf(row: RaftRow, server: string): Role {
  const m = row.members.get(server);
  if (!m) return "absent";
  if (row.leader === server) return "leader";
  return m.current ? "follower" : "stale";
}

function shorten(s: string, n = 36): string {
  if (s.length <= n) return s;
  return `${s.slice(0, n - 1)}…`;
}

// Suppress lint warning until consumed elsewhere — we use it via the API
// indirectly through aggregated state.
void ({} as AggregatedConsumer);

// ---------- distribution chart ------------------------------------------

function DistributionChart({ stats, servers }: { stats: ServerStats[]; servers: string[] }) {
  void servers;
  const max = Math.max(
    1,
    ...stats.map((s) => s.streamLeader + s.streamFollower + s.consumerLeader + s.consumerFollower),
  );
  return (
    <div className="topology-dist">
      <div className="topology-dist-head">
        <span className="muted">Raft-group membership per server (L = leader, F = follower)</span>
        <Legend />
      </div>
      <div className="topology-dist-rows">
        {stats.map((s) => {
          const total = s.streamLeader + s.streamFollower + s.consumerLeader + s.consumerFollower;
          const pct = (n: number) => (total === 0 ? 0 : (n / max) * 100);
          return (
            <div className="topology-dist-row" key={s.name}>
              <div className="topology-dist-label">
                <div className="topology-dist-server">
                  <span className="mono">{s.name}</span>
                  {s.metaLeader ? (
                    <span title="meta leader" className="meta-badge">
                      <Crown size={11} /> meta
                    </span>
                  ) : null}
                </div>
                <div className="topology-dist-counts">
                  <span title="stream-raft leaders">
                    <CircleDot size={10} className="role-leader-text" /> {num(s.streamLeader)}
                  </span>
                  <span title="stream-raft followers">
                    <CircleDot size={10} className="role-follower-text" /> {num(s.streamFollower)}
                  </span>
                  <span title="consumer-raft leaders">
                    <Crown size={10} className="role-leader-text" /> {num(s.consumerLeader)}
                  </span>
                  <span title="consumer-raft followers">
                    <Minus size={10} className="role-follower-text" /> {num(s.consumerFollower)}
                  </span>
                </div>
              </div>
              <div className="topology-dist-bar">
                <span
                  className="seg seg-stream-leader"
                  style={{ width: `${pct(s.streamLeader)}%` }}
                  title={`${s.streamLeader} stream leaders`}
                />
                <span
                  className="seg seg-stream-follower"
                  style={{ width: `${pct(s.streamFollower)}%` }}
                  title={`${s.streamFollower} stream followers`}
                />
                <span
                  className="seg seg-consumer-leader"
                  style={{ width: `${pct(s.consumerLeader)}%` }}
                  title={`${s.consumerLeader} consumer leaders`}
                />
                <span
                  className="seg seg-consumer-follower"
                  style={{ width: `${pct(s.consumerFollower)}%` }}
                  title={`${s.consumerFollower} consumer followers`}
                />
                <span className="topology-dist-total">{num(total)}</span>
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}

function Legend() {
  return (
    <div className="topology-legend">
      <span>
        <i className="swatch seg-stream-leader"></i> stream L
      </span>
      <span>
        <i className="swatch seg-stream-follower"></i> stream F
      </span>
      <span>
        <i className="swatch seg-consumer-leader"></i> consumer L
      </span>
      <span>
        <i className="swatch seg-consumer-follower"></i> consumer F
      </span>
    </div>
  );
}

// ---------- selection hint ---------------------------------------------

// SelectionHint names the leader and replicas of a selected raft group,
// or the dependent streams of a selected server, in text (so the
// highlight is also readable without the heatmap colors).
function SelectionHint({
  selection,
  rows,
  streamRows,
  consumerRows,
  onClear,
}: {
  selection: Selection;
  rows: RaftRow[];
  streamRows: RaftRow[];
  consumerRows: RaftRow[];
  onClear: () => void;
}) {
  if (!selection) return null;

  let text = "";
  if (selection.kind === "row") {
    const r = rows.find((x) => x.id === selection.id);
    text = r
      ? `selected ${r.label} — leader ${r.leader ?? "none"} · replicas ` +
        `${[...r.members.keys()].join(", ")}`
      : "the selected raft group is no longer in the overview";
  } else {
    const inRows = (list: RaftRow[]) => list.filter((r) => r.members.has(selection.name));
    const streams = inRows(streamRows);
    const consumers = inRows(consumerRows);
    const leads = [...streams, ...consumers].filter((r) => r.leader === selection.name).length;
    text =
      `selected server ${selection.name} — ${streams.length} stream(s) and ` +
      `${consumers.length} consumer group(s) depend on it, leads ${leads}`;
  }

  return (
    <div className="topo-selection" role="status">
      <span>{text}</span>
      <button className="link-btn" onClick={onClear}>
        clear
      </button>
    </div>
  );
}

// ---------- heatmap -----------------------------------------------------

function Heatmap({
  servers,
  rows,
  selection,
  onSelectRow,
  onSelectServer,
}: {
  servers: string[];
  rows: RaftRow[];
  selection: Selection;
  onSelectRow: (id: string) => void;
  onSelectServer: (name: string) => void;
}) {
  if (rows.length === 0) return <div className="muted">no raft groups</div>;
  const selectedRow = selection?.kind === "row" ? selection.id : null;
  const selectedServer = selection?.kind === "server" ? selection.name : null;
  return (
    <div className="topology-matrix-wrap">
      <table className="topology-matrix">
        <thead>
          <tr>
            <th className="raft-label">raft group</th>
            {servers.map((s) => (
              <th
                key={s}
                className={`server-col${selectedServer === s ? " col-sel" : ""}`}
                title={`${s} — click to highlight the streams that depend on this server`}
              >
                <button className="link-btn mono" onClick={() => onSelectServer(s)}>
                  {shortServer(s)}
                </button>
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => {
            const dimmed = selectedServer !== null && !r.members.has(selectedServer);
            const sel = selectedRow === r.id;
            return (
              <tr key={r.id} className={clsx(sel && "row-sel", dimmed && "row-dim")}>
                <td
                  className="raft-label"
                  title={`${r.label} — click to highlight its leader and replicas`}
                >
                  <button className="link-btn mono" onClick={() => onSelectRow(r.id)}>
                    {r.label}
                  </button>
                </td>
                {servers.map((s) => {
                  const role = roleOf(r, s);
                  return (
                    <td
                      key={s}
                      className={clsx(`role role-${role}`, sel && role !== "absent" && "cell-sel")}
                    >
                      <RoleGlyph role={role} />
                    </td>
                  );
                })}
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function RoleGlyph({ role }: { role: Role }) {
  switch (role) {
    case "leader":
      return <span title="leader">L</span>;
    case "follower":
      return <span title="follower">F</span>;
    case "stale":
      return <span title="stale follower">·</span>;
    default:
      return <span></span>;
  }
}

function shortServer(s: string): string {
  // js-nats-production-3 → "prod-3" when the name ends in a replica number;
  // otherwise return last 12 chars.
  const m = s.match(/^(.*?)-(\d+)$/);
  if (m) return m[2] ? `…-${m[2]}` : s;
  return s.length > 14 ? `…${s.slice(-12)}` : s;
}

// MetaStepdownButton — small inline action next to the Meta raft heading.
// The SSE stream will deliver the new state within the cache period
// (≤10s by default), so we don't need to force a refresh here.
function MetaStepdownButton({ cluster, leader }: { cluster: string; leader: string | undefined }) {
  const confirm = useConfirm();
  const toast = useToast();
  const canWrite = useCanWrite();
  async function go() {
    if (
      !(await confirm.ask(
        "Step down meta leader",
        `Force ${leader ?? "the current meta leader"} on ${cluster} to step down? Triggers a re-election.`,
        "primary",
      ))
    )
      return;
    try {
      await api.metaStepdown(cluster);
      toast.push(`meta leader step-down requested on ${cluster}`, "ok");
    } catch (e) {
      toast.push(`step-down failed: ${(e as Error).message}`, "error");
    }
  }
  if (!canWrite) return null;
  return (
    <button
      className="link-btn"
      onClick={go}
      title="Force meta-cluster raft re-election"
      style={{ fontSize: 12 }}
    >
      ↻ step down
    </button>
  );
}
