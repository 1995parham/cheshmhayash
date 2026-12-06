import clsx from "clsx";
import {
  Activity,
  Database,
  LogOut,
  Network,
  Radio,
  RefreshCw,
  Server,
  TrendingUp,
  Users,
} from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { type ApiError, api } from "./api";
import { AccountsView } from "./components/AccountsView";
import { ConfirmProvider } from "./components/ConfirmDialog";
import { Footer } from "./components/Footer";
import { HealthView } from "./components/HealthView";
import { JetStreamView } from "./components/JetStreamView";
import { LoginScreen } from "./components/LoginScreen";
import { ServersView } from "./components/ServersView";
import { TapView } from "./components/TapView";
import { TopologyView } from "./components/TopologyView";
import { TrendView } from "./components/TrendView";
import { canWrite, displayName, useAuth } from "./hooks/useAuth";
import { CanWriteProvider } from "./state/access";
import { ToastProvider, useToast } from "./state/toast";

type Tab = "servers" | "accounts" | "jetstream" | "health" | "topology" | "trends" | "tap";

const TABS: Tab[] = ["servers", "accounts", "jetstream", "health", "topology", "trends", "tap"];

// The active tab lives in the URL hash (#health), so a tab can be linked
// and survives a reload.
function tabFromHash(): Tab {
  const h = window.location.hash.slice(1);
  return TABS.find((t) => t === h) ?? "servers";
}

export function App() {
  return (
    <ToastProvider>
      <ConfirmProvider>
        <Shell />
      </ConfirmProvider>
    </ToastProvider>
  );
}

function Shell() {
  const { status, logout } = useAuth();
  const [clusters, setClusters] = useState<string[]>([]);
  const [cluster, setCluster] = useState<string | null>(null);
  const [tab, setTabState] = useState<Tab>(tabFromHash);
  const setTab = useCallback((t: Tab) => {
    setTabState(t);
    window.history.replaceState(null, "", `#${t}`);
  }, []);

  useEffect(() => {
    const onHash = () => setTabState(tabFromHash());
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, []);
  const [refreshKey, setRefreshKey] = useState(0);
  const [bootErr, setBootErr] = useState<string | null>(null);
  const toast = useToast();

  // Hold cluster discovery until we know the user is allowed in. /api/admin
  // returns 401 when auth is on and the cookie is missing — fetching too
  // early just produces a misleading bootErr.
  const canFetch = status.state === "disabled" || status.state === "authenticated";

  useEffect(() => {
    if (!canFetch) return;
    const ctl = new AbortController();
    api
      .clusters(ctl.signal)
      .then((names) => {
        if (ctl.signal.aborted) return;
        setClusters(names);
        setCluster(names[0] ?? null);
      })
      .catch((e: ApiError) => !ctl.signal.aborted && setBootErr(e.message));
    return () => ctl.abort();
  }, [canFetch]);

  const refresh = useCallback(() => setRefreshKey((n) => n + 1), []);

  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      const t = e.target as HTMLElement | null;
      if (t?.matches("input,select,textarea")) return;
      if (e.key === "r" && !e.metaKey && !e.ctrlKey) refresh();
    }
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [refresh]);

  if (status.state === "loading") {
    return null;
  }
  if (status.state === "anonymous") {
    return <LoginScreen mode={status.mode} />;
  }

  const writable = canWrite(status);
  const readOnly = status.state === "authenticated" && status.identity.role === "readonly";
  // In jwt mode the gateway owns the session — there's no server-side logout
  // to call, so hide the sign-out control.
  const canSignOut = status.state === "authenticated" && status.identity.mode !== "jwt";

  return (
    <CanWriteProvider value={writable}>
      <section className="hero" aria-label="cheshmhayash">
        <div className="hero-overlay">
          <h1 className="hero-title">cheshmhayash</h1>
          <p className="hero-sub">NATS administration panel</p>
        </div>
      </section>

      <header className="topbar">
        <nav className="tabs">
          <button className={clsx(tab === "servers" && "active")} onClick={() => setTab("servers")}>
            <Server size={14} /> Servers
          </button>
          <button
            className={clsx(tab === "accounts" && "active")}
            onClick={() => setTab("accounts")}
          >
            <Users size={14} /> Accounts
          </button>
          <button
            className={clsx(tab === "jetstream" && "active")}
            onClick={() => setTab("jetstream")}
          >
            <Database size={14} /> JetStream
          </button>
          <button className={clsx(tab === "health" && "active")} onClick={() => setTab("health")}>
            <Activity size={14} /> Health
          </button>
          <button
            className={clsx(tab === "topology" && "active")}
            onClick={() => setTab("topology")}
          >
            <Network size={14} /> Topology
          </button>
          <button className={clsx(tab === "trends" && "active")} onClick={() => setTab("trends")}>
            <TrendingUp size={14} /> Trends
          </button>
          <button className={clsx(tab === "tap" && "active")} onClick={() => setTab("tap")}>
            <Radio size={14} /> Tap
          </button>
        </nav>
        <div className="cluster-picker">
          <label htmlFor="cluster">cluster</label>
          <select
            id="cluster"
            className="select-pill"
            value={cluster ?? ""}
            onChange={(e) => setCluster(e.target.value)}
            disabled={clusters.length === 0}
          >
            {clusters.map((c) => (
              <option key={c} value={c}>
                {c}
              </option>
            ))}
          </select>
          <button
            className="icon-btn"
            title="Refresh (R)"
            onClick={() => {
              refresh();
              toast.push("refreshed");
            }}
          >
            <RefreshCw size={14} />
          </button>
          {status.state === "authenticated" ? (
            <div className="user-menu">
              {readOnly ? (
                <span
                  className="role-badge"
                  title="You have read-only access; write actions are hidden."
                >
                  read-only
                </span>
              ) : null}
              <span className="who" title={status.identity.email ?? status.identity.sub ?? ""}>
                {displayName(status.identity)}
              </span>
              {canSignOut ? (
                <button
                  className="icon-btn"
                  title="Sign out"
                  onClick={() => {
                    void logout().then(() => {
                      window.location.href = "/";
                    });
                  }}
                >
                  <LogOut size={14} />
                </button>
              ) : null}
            </div>
          ) : null}
        </div>
      </header>

      <main>
        {bootErr ? (
          <div className="empty">unable to load clusters: {bootErr}</div>
        ) : !cluster ? (
          <div className="empty">no clusters configured</div>
        ) : tab === "servers" ? (
          <ServersView cluster={cluster} refreshKey={refreshKey} />
        ) : tab === "accounts" ? (
          <AccountsView cluster={cluster} />
        ) : tab === "jetstream" ? (
          <JetStreamView cluster={cluster} refreshKey={refreshKey} />
        ) : tab === "health" ? (
          <HealthView cluster={cluster} refreshKey={refreshKey} />
        ) : tab === "topology" ? (
          <TopologyView cluster={cluster} refreshKey={refreshKey} />
        ) : tab === "trends" ? (
          <TrendView cluster={cluster} refreshKey={refreshKey} />
        ) : (
          <TapView key={cluster} cluster={cluster} />
        )}
      </main>
      <Footer />
    </CanWriteProvider>
  );
}
