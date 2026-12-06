import clsx from "clsx";
import { Pause, Play, Square, Trash2 } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { ApiError, openTap, tapConfig } from "../api";
import type { TapConfig, TapMessage, TapSchemaSource, TapSchemas, TapStats } from "../types";

// The newest messages kept on screen; older ones scroll out.
const KEEP = 500;

// The account pick that means "a login typed here". Tap account names come
// from settings.toml, and a NATS account name never has a space.
const CUSTOM = "custom login";

interface Props {
  cluster: string;
}

type Phase = "idle" | "live" | "ended" | "error";

// TapView streams decoded messages of a subject from /api/tap. The server
// decodes payloads (protobuf by the configured schemas, else JSON, text,
// a schemaless protobuf dump or base64) and enforces the allow list and
// the rate and time limits; this view only shows what arrives.
export function TapView({ cluster }: Props) {
  const [cfg, setCfg] = useState<TapConfig | null>(null);
  const [cfgErr, setCfgErr] = useState<string | null>(null);
  const [subject, setSubject] = useState("");
  const [type, setType] = useState("");
  // The tap account to subscribe with; "" is the cluster's own login and
  // CUSTOM the user and password typed below.
  const [account, setAccount] = useState("");
  const [user, setUser] = useState("");
  const [password, setPassword] = useState("");
  const [filter, setFilter] = useState("");
  const [messages, setMessages] = useState<TapMessage[]>([]);
  const [stats, setStats] = useState<TapStats | null>(null);
  const [phase, setPhase] = useState<Phase>("idle");
  const [note, setNote] = useState<string | null>(null);
  const [paused, setPaused] = useState(false);
  const pausedRef = useRef(false);
  const abort = useRef<AbortController | null>(null);

  useEffect(() => {
    const ctl = new AbortController();
    tapConfig(ctl.signal)
      .then((c) => {
        if (ctl.signal.aborted) return;
        setCfg(c);
        setSubject((s) => s || (c.allow[0] ?? ""));
      })
      .catch(
        (e: ApiError) =>
          !ctl.signal.aborted &&
          setCfgErr(e.status === 404 ? "off" : e.message || `HTTP ${e.status}`),
      );
    return () => ctl.abort();
  }, []);

  // A cluster change or leaving the tab stops a running tap; the accounts
  // belong to the cluster, so the pick resets too.
  // biome-ignore lint/correctness/useExhaustiveDependencies: cluster is the intentional trigger.
  useEffect(() => {
    setAccount("");
    setPassword("");
    return () => abort.current?.abort();
  }, [cluster]);

  function stop() {
    abort.current?.abort();
    abort.current = null;
    setPhase((p) => (p === "live" ? "ended" : p));
  }

  async function start() {
    if (!subject.trim()) {
      setNote("enter a subject, for example orders.>");
      return;
    }
    const custom = account === CUSTOM;
    if (custom && (!user.trim() || !password)) {
      setNote("enter the NATS user and password to tap with");
      return;
    }
    stop();
    const ctl = new AbortController();
    abort.current = ctl;
    setMessages([]);
    setStats(null);
    setNote(null);
    setPhase("live");
    try {
      const login = custom ? { user: user.trim(), password } : null;
      await openTap(
        cluster,
        subject.trim(),
        type.trim(),
        custom ? "" : account,
        login,
        ctl.signal,
        {
          onMessage: (m) => {
            if (pausedRef.current) return;
            setMessages((prev) => [m, ...prev].slice(0, KEEP));
          },
          onStats: setStats,
          onEnd: (reason) =>
            setNote(
              reason === "max_duration" ? "the tap reached its time limit" : `ended: ${reason}`,
            ),
        },
      );
      if (!ctl.signal.aborted) setPhase("ended");
    } catch (e) {
      if (ctl.signal.aborted) return;
      setPhase("error");
      setNote(e instanceof ApiError ? e.message : (e as Error).message);
    }
  }

  function togglePause() {
    pausedRef.current = !pausedRef.current;
    setPaused(pausedRef.current);
  }

  if (cfgErr === "off") {
    return (
      <div className="empty">
        The live tap is off. Set <code>[tap] enabled = true</code> in settings.toml (or{" "}
        <code>tap.enabled</code> in the Helm chart) to turn it on.
      </div>
    );
  }
  if (cfgErr) return <div className="empty">tap unavailable: {cfgErr}</div>;
  if (!cfg) return <div className="spinner">loading…</div>;
  if (!cfg.can_tap) {
    return <div className="empty">The live tap needs the admin role.</div>;
  }

  const login = cfg.clusters?.find((c) => c.name === cluster);
  const accounts = login?.accounts ?? [];
  const loginLabel = login?.login_account
    ? `cluster login (${login.login_account})`
    : "cluster login";

  const needle = filter.trim().toLowerCase();
  const shown = needle
    ? messages.filter(
        (m) =>
          m.subject.toLowerCase().includes(needle) ||
          JSON.stringify(m.payload).toLowerCase().includes(needle),
      )
    : messages;

  return (
    <section className="tap">
      <div className="account-bar">
        <label htmlFor="tap-subject">subject</label>
        <input
          id="tap-subject"
          placeholder="orders.>"
          spellCheck={false}
          value={subject}
          onChange={(e) => setSubject(e.target.value)}
          onKeyDown={(e) => e.key === "Enter" && void start()}
          list="tap-allow"
        />
        <datalist id="tap-allow">
          {cfg.allow.map((a) => (
            <option key={a} value={a} />
          ))}
        </datalist>
        <select
          aria-label="account"
          title="A tap sees only the messages of the account its login is in"
          value={account}
          onChange={(e) => setAccount(e.target.value)}
          disabled={phase === "live"}
        >
          <option value="">{loginLabel}</option>
          {accounts.map((a) => (
            <option key={a} value={a}>
              {a}
            </option>
          ))}
          {cfg.custom_login ? <option value={CUSTOM}>other login…</option> : null}
        </select>
        {account === CUSTOM ? (
          <>
            <input
              aria-label="NATS user"
              placeholder="NATS user"
              autoComplete="off"
              spellCheck={false}
              value={user}
              onChange={(e) => setUser(e.target.value)}
              disabled={phase === "live"}
            />
            <input
              aria-label="NATS password"
              placeholder="password"
              type="password"
              autoComplete="new-password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              onKeyDown={(e) => e.key === "Enter" && void start()}
              disabled={phase === "live"}
            />
          </>
        ) : null}
        <input
          aria-label="protobuf type"
          placeholder="type (optional), e.g. backend:ride.Accept"
          spellCheck={false}
          value={type}
          onChange={(e) => setType(e.target.value)}
        />
        {phase === "live" ? (
          <button onClick={stop} title="Stop the tap">
            <Square size={13} /> Stop
          </button>
        ) : (
          <button onClick={() => void start()} title="Start the tap">
            <Play size={13} /> Start
          </button>
        )}
        <button onClick={togglePause} disabled={phase !== "live"} title="Stop adding messages">
          <Pause size={13} /> {paused ? "Resume" : "Pause"}
        </button>
        <button onClick={() => setMessages([])} title="Clear">
          <Trash2 size={13} />
        </button>
        <input
          aria-label="filter"
          placeholder="filter shown messages"
          spellCheck={false}
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
        />
      </div>

      <div className="tap-status muted">
        <span className={clsx("dot", phase === "live" && "live")} /> {phase}
        {stats ? (
          <>
            {" · "}received {stats.received} · shown {stats.sent}
            {stats.skipped ? ` · skipped ${stats.skipped} (over ${cfg.max_rate}/s)` : ""}
            {stats.dropped ? ` · dropped ${stats.dropped}` : ""}
          </>
        ) : null}
        {" · "}limit {cfg.max_rate}/s, {Math.round(cfg.max_duration_seconds / 60)} min
        {cfg.allow.length ? ` · allowed: ${cfg.allow.join(", ")}` : ""}
        {account === "" && login?.login_account ? (
          <div className="tap-account-note">
            Subscribing in account <code>{login.login_account}</code>: a tap sees only the messages
            of the account its login is in.
            {accounts.length > 0 || cfg.custom_login
              ? " Pick a tap account or another login to see another account's messages."
              : " Add [[nats.tap_accounts]] to this cluster to tap another account."}
          </div>
        ) : null}
        {account === CUSTOM ? (
          <div className="tap-account-note">
            The login is used for this tap only and is not stored. The tap sees the messages of the
            account the login is in.
          </div>
        ) : null}
        {note ? <div className="tap-note">{note}</div> : null}
      </div>

      <SchemasNote schemas={cfg.schemas} />

      {shown.length === 0 ? (
        <div className="muted">
          {phase === "live" ? "waiting for messages…" : "Start a tap to see decoded messages."}
        </div>
      ) : (
        <ul className="tap-list">
          {shown.map((m) => (
            <li key={m.seq}>
              <details>
                <summary>
                  <span className="mono muted">{new Date(m.time).toLocaleTimeString()}</span>
                  <span className="mono">{m.subject}</span>
                  <span className={clsx("meta-badge", `tap-${m.format}`)}>
                    {m.type ?? m.format}
                  </span>
                  <span className="muted">{m.size} B</span>
                  {m.notes?.length ? <span className="tap-warn">⚠ {m.notes.length}</span> : null}
                </summary>
                {m.type ? <MessageSchema type={m.type} sources={cfg.schemas.sources} /> : null}
                {m.notes?.map((n) => (
                  <div key={n} className="tap-note">
                    {n}
                  </div>
                ))}
                {m.headers ? <pre className="raw">{JSON.stringify(m.headers, null, 2)}</pre> : null}
                <pre className="raw">{JSON.stringify(m.payload, null, 2)}</pre>
              </details>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

// SchemasNote says which protobuf schemas decode the tap and where their
// .proto files live, so people know where to read a message definition.
function SchemasNote({ schemas }: { schemas: TapSchemas }) {
  if (schemas.sources.length === 0) {
    return (
      <div className="tap-schemas muted">
        No protobuf schemas are loaded: payloads show as JSON, text or a schemaless dump. Add{" "}
        <code>[[schemas.sources]]</code> to settings.toml to decode protobuf.
      </div>
    );
  }
  return (
    <details className="tap-schemas">
      <summary>
        Schemas: {schemas.sources.map((s) => s.name).join(", ")}
        <span className="muted">
          {" · "}a message type is <code>source:package.Message</code>
          {schemas.type_header ? (
            <>
              {" · "}type from the <code>{schemas.type_header}</code> header, then the subject rules
            </>
          ) : (
            " · type from the subject rules"
          )}
        </span>
      </summary>
      <table className="tap-schemas-table">
        <thead>
          <tr>
            <th>source</th>
            <th>where to read it</th>
            <th>loaded from</th>
            <th>messages</th>
          </tr>
        </thead>
        <tbody>
          {schemas.sources.map((s) => (
            <tr key={s.name}>
              <td className="mono">{s.name}</td>
              <td>
                <Repository source={s} />
              </td>
              <td className="mono muted">
                {s.type}: {s.path}
              </td>
              <td>
                {s.messages}
                {s.skipped ? <span className="tap-warn"> · {s.skipped} files skipped</span> : null}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {schemas.subjects.length ? (
        <table className="tap-schemas-table">
          <thead>
            <tr>
              <th>subject</th>
              <th>message type</th>
            </tr>
          </thead>
          <tbody>
            {schemas.subjects.map((r) => (
              <tr key={r.match}>
                <td className="mono">{r.match}</td>
                <td className="mono">{r.message}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : null}
    </details>
  );
}

// MessageSchema names the source of a decoded message and links to it.
function MessageSchema({ type, sources }: { type: string; sources: TapSchemaSource[] }) {
  const [name, message] = type.includes(":") ? type.split(":", 2) : ["", type];
  const source = sources.find((s) => s.name === name);
  return (
    <div className="tap-schema muted">
      schema: <span className="mono">{message}</span>
      {source ? (
        <>
          {" from "}
          <span className="mono">{source.name}</span>
          {" · "}
          <Repository source={source} />
        </>
      ) : null}
    </div>
  );
}

// Repository links to a source's repository, or says where it is loaded
// from when settings.toml names none.
function Repository({ source }: { source: TapSchemaSource }) {
  const repo = source.repository;
  if (!repo) return <span className="muted">no repository set</span>;
  if (/^https?:\/\//.test(repo)) {
    return (
      <a href={repo} target="_blank" rel="noreferrer" className="mono">
        {repo}
      </a>
    );
  }
  return <span className="mono">{repo}</span>;
}
