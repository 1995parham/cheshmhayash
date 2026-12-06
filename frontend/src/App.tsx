import clsx from "clsx";
import {
  Activity,
  Database,
  LogOut,
  type LucideIcon,
  Network,
  Radio,
  RefreshCw,
  Server,
  TrendingUp,
  Users,
} from "lucide-react";
import {
  lazy,
  type KeyboardEvent as ReactKeyboardEvent,
  Suspense,
  useCallback,
  useEffect,
  useState,
} from "react";
import { type ApiError, api } from "./api";
import { ConfirmProvider } from "./components/ConfirmDialog";
import { ErrorBoundary } from "./components/ErrorBoundary";
import { Footer } from "./components/Footer";
import { LoginScreen } from "./components/LoginScreen";
import { canWrite, displayName, useAuth } from "./hooks/useAuth";
import { CanWriteProvider } from "./state/access";
import { ToastProvider, useToast } from "./state/toast";

// Each tab view is its own chunk, loaded the first time the tab opens, so
// the first paint downloads only the shell and the active tab.
const ServersView = lazy(() =>
  import("./components/ServersView").then((m) => ({ default: m.ServersView })),
);
const AccountsView = lazy(() =>
  import("./components/AccountsView").then((m) => ({ default: m.AccountsView })),
);
const JetStreamView = lazy(() =>
  import("./components/JetStreamView").then((m) => ({ default: m.JetStreamView })),
);
const HealthView = lazy(() =>
  import("./components/HealthView").then((m) => ({ default: m.HealthView })),
);
const TopologyView = lazy(() =>
  import("./components/TopologyView").then((m) => ({ default: m.TopologyView })),
);
const TrendView = lazy(() =>
  import("./components/TrendView").then((m) => ({ default: m.TrendView })),
);
const TapView = lazy(() => import("./components/TapView").then((m) => ({ default: m.TapView })));

type Tab = "servers" | "accounts" | "jetstream" | "health" | "topology" | "trends" | "tap";

const TABS: { id: Tab; label: string; Icon: LucideIcon }[] = [
  { id: "servers", label: "Servers", Icon: Server },
  { id: "accounts", label: "Accounts", Icon: Users },
  { id: "jetstream", label: "JetStream", Icon: Database },
  { id: "health", label: "Health", Icon: Activity },
  { id: "topology", label: "Topology", Icon: Network },
  { id: "trends", label: "Trends", Icon: TrendingUp },
  { id: "tap", label: "Tap", Icon: Radio },
];

// The active tab lives in the URL hash (#health), so a tab can be linked
// and survives a reload.
function tabFromHash(): Tab {
  const h = window.location.hash.slice(1);
  return TABS.find((t) => t.id === h)?.id ?? "servers";
}

export function App() {
  return (
    <ErrorBoundary label="The panel">
      <ToastProvider>
        <ConfirmProvider>
          <Shell />
        </ConfirmProvider>
      </ToastProvider>
    </ErrorBoundary>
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
        <TabList tab={tab} onSelect={setTab} />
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
        <div id={PANEL_ID} role="tabpanel" aria-labelledby={tabId(tab)}>
          {bootErr ? (
            <div className="empty">unable to load clusters: {bootErr}</div>
          ) : !cluster ? (
            <div className="empty">no clusters configured</div>
          ) : (
            // A new tab starts with a fresh boundary and a cluster switch clears
            // the error, so an error in one view does not stick to the next.
            <ErrorBoundary key={tab} resetKey={cluster} label={`The ${tab} tab`}>
              <Suspense fallback={<div className="spinner">loading {tab}…</div>}>
                {tab === "servers" ? (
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
              </Suspense>
            </ErrorBoundary>
          )}
        </div>
      </main>
      <Footer />
    </CanWriteProvider>
  );
}

const PANEL_ID = "tabpanel";
const tabId = (t: Tab) => `tab-${t}`;

// TAB_KEYS maps a key to the index of the tab it moves to, from the
// index i of the selected tab among n tabs.
const TAB_KEYS: Partial<Record<string, (i: number, n: number) => number>> = {
  ArrowRight: (i, n) => (i + 1) % n,
  ArrowLeft: (i, n) => (i - 1 + n) % n,
  Home: () => 0,
  End: (_, n) => n - 1,
};

// TabList is the WAI-ARIA tabs pattern: one tab stop for the strip (the
// selected tab), Left/Right move to the previous/next tab and wrap,
// Home/End jump to the first/last; moving also selects the tab.
function TabList({ tab, onSelect }: { tab: Tab; onSelect: (t: Tab) => void }) {
  function onKeyDown(e: ReactKeyboardEvent<HTMLDivElement>) {
    const move = TAB_KEYS[e.key];
    if (!move) return;
    e.preventDefault();
    const t =
      TABS[
        move(
          TABS.findIndex((x) => x.id === tab),
          TABS.length,
        )
      ].id;
    onSelect(t);
    e.currentTarget.querySelector<HTMLButtonElement>(`#${tabId(t)}`)?.focus();
  }

  return (
    <div className="tabs" role="tablist" aria-label="Views" onKeyDown={onKeyDown}>
      {TABS.map(({ id, label, Icon }) => (
        <button
          key={id}
          type="button"
          role="tab"
          id={tabId(id)}
          aria-selected={tab === id}
          aria-controls={PANEL_ID}
          tabIndex={tab === id ? 0 : -1}
          className={clsx(tab === id && "active")}
          onClick={() => onSelect(id)}
        >
          <Icon size={14} aria-hidden /> {label}
        </button>
      ))}
    </div>
  );
}
