import type {
  AggregatedAccount,
  AggregatedConsumer,
  AggregatedOverview,
  AggregatedStream,
  ConsumerHistoryReport,
  HealthReport,
  HistoryReport,
  JszData,
  PingReply,
  ServersHistoryReport,
  StreamHistoryReport,
  TapConfig,
  TapMessage,
  TapStats,
} from "./types";

export class ApiError extends Error {
  status: number;
  body: unknown;
  constructor(status: number, body: unknown) {
    const msg =
      body && typeof body === "object" && "message" in body && typeof body.message === "string"
        ? body.message
        : typeof body === "string" && body.trim()
          ? body.trim()
          : `HTTP ${status}`;
    super(msg);
    this.status = status;
    this.body = body;
  }
}

// readBody returns an error reply's body: the parsed JSON when it is
// JSON, else the plain text. The body is read once, as text, because a
// Response body can be consumed only once.
export async function readBody(r: Response): Promise<unknown> {
  const text = await r.text();
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

// http sends one request. Pass the signal of an AbortController to drop
// the request when the view that asked for it goes away or its inputs
// change, so an old reply cannot overwrite a newer one.
async function http<T>(
  method: string,
  url: string,
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  const init: RequestInit = { method, signal };
  if (body !== undefined) {
    init.headers = { "Content-Type": "application/json" };
    init.body = JSON.stringify(body);
  }
  const r = await fetch(url, init);
  if (!r.ok) throw new ApiError(r.status, await readBody(r));
  return (await r.json()) as T;
}

const enc = encodeURIComponent;

// ---- Admin --------------------------------------------------------------
export const api = {
  version: (signal?: AbortSignal) =>
    http<{ version: string }>("GET", "/api/version", undefined, signal),
  clusters: (signal?: AbortSignal) =>
    http<string[]>("GET", "/api/admin/clusters", undefined, signal),
  ping: (c: string, signal?: AbortSignal) =>
    http<PingReply[]>("GET", `/api/admin/clusters/${enc(c)}/servers`, undefined, signal),
  pingEndpoint: <T = unknown>(c: string, ep: string) =>
    http<T[]>("GET", `/api/admin/clusters/${enc(c)}/servers/${ep}`),
  server: <T = unknown>(c: string, id: string, ep: string, signal?: AbortSignal) =>
    http<T>("GET", `/api/admin/clusters/${enc(c)}/servers/${enc(id)}/${ep}`, undefined, signal),
  account: <T = unknown>(c: string, acct: string, ep: string, signal?: AbortSignal) =>
    http<T[]>(
      "GET",
      `/api/admin/clusters/${enc(c)}/accounts/${enc(acct)}/${ep}`,
      undefined,
      signal,
    ),
  reload: (c: string, id: string) =>
    http<unknown>("POST", `/api/admin/clusters/${enc(c)}/servers/${enc(id)}/actions/reload`),
  lameDuck: (c: string, id: string) =>
    http<unknown>("POST", `/api/admin/clusters/${enc(c)}/servers/${enc(id)}/actions/lame-duck`),
  kick: (c: string, id: string, cid: number) =>
    http<unknown>("POST", `/api/admin/clusters/${enc(c)}/servers/${enc(id)}/actions/kick`, { cid }),

  // ---- JSM -------------------------------------------------------------
  jsOverview: (c: string, signal?: AbortSignal) =>
    http<{ server: { name: string }; data: JszData }[]>(
      "GET",
      `/api/jsm/clusters/${enc(c)}/overview`,
      undefined,
      signal,
    ),
  jsOverviewLive: (c: string) =>
    http<{ server: { name: string }; data: JszData }[]>(
      "GET",
      `/api/jsm/clusters/${enc(c)}/overview?live=true`,
    ),
  jsOverviewStreamURL: (c: string) => `/api/jsm/clusters/${enc(c)}/overview/stream`,
  health: (c: string, minIdle: string, minPending: number, signal?: AbortSignal) =>
    http<HealthReport>(
      "GET",
      `/api/jsm/clusters/${enc(c)}/health?min_idle=${enc(minIdle)}&min_pending=${minPending}`,
      undefined,
      signal,
    ),
  streams: (c: string, offset = 0) =>
    http<unknown>("GET", `/api/jsm/clusters/${enc(c)}/streams?offset=${offset}`),
  stream: (c: string, s: string) =>
    http<unknown>("GET", `/api/jsm/clusters/${enc(c)}/streams/${enc(s)}`),
  updateStream: (c: string, s: string, config: unknown) =>
    http<unknown>("PUT", `/api/jsm/clusters/${enc(c)}/streams/${enc(s)}`, config),
  purgeStream: (c: string, s: string) =>
    http<unknown>("POST", `/api/jsm/clusters/${enc(c)}/streams/${enc(s)}/purge?confirm=true`),
  deleteStream: (c: string, s: string) =>
    http<unknown>("DELETE", `/api/jsm/clusters/${enc(c)}/streams/${enc(s)}?confirm=true`),
  consumers: (c: string, s: string, offset = 0) =>
    http<unknown>(
      "GET",
      `/api/jsm/clusters/${enc(c)}/streams/${enc(s)}/consumers?offset=${offset}`,
    ),
  consumer: (c: string, s: string, n: string) =>
    http<unknown>("GET", `/api/jsm/clusters/${enc(c)}/streams/${enc(s)}/consumers/${enc(n)}`),
  deleteConsumer: (c: string, s: string, n: string) =>
    http<unknown>(
      "DELETE",
      `/api/jsm/clusters/${enc(c)}/streams/${enc(s)}/consumers/${enc(n)}?confirm=true`,
    ),
  metaStepdown: (c: string) =>
    http<unknown>("POST", `/api/jsm/clusters/${enc(c)}/actions/meta-stepdown?confirm=true`),
  streamStepdown: (c: string, s: string) =>
    http<unknown>(
      "POST",
      `/api/jsm/clusters/${enc(c)}/streams/${enc(s)}/actions/stepdown?confirm=true`,
    ),
  consumerStepdown: (c: string, s: string, n: string) =>
    http<unknown>(
      "POST",
      `/api/jsm/clusters/${enc(c)}/streams/${enc(s)}/consumers/${enc(n)}/actions/stepdown?confirm=true`,
    ),

  // ---- Overview history (bounded trends; reads backend memory only) -----
  jsHistory: (c: string, signal?: AbortSignal) =>
    http<HistoryReport>("GET", `/api/jsm/clusters/${enc(c)}/history`, undefined, signal),
  jsHistoryServers: (c: string, signal?: AbortSignal) =>
    http<ServersHistoryReport>(
      "GET",
      `/api/jsm/clusters/${enc(c)}/history/servers`,
      undefined,
      signal,
    ),
  jsHistoryStream: (c: string, account: string, stream: string, signal?: AbortSignal) =>
    http<StreamHistoryReport>(
      "GET",
      `/api/jsm/clusters/${enc(c)}/history/streams/${enc(stream)}?account=${enc(account)}`,
      undefined,
      signal,
    ),
  jsHistoryConsumer: (
    c: string,
    account: string,
    stream: string,
    consumer: string,
    signal?: AbortSignal,
  ) =>
    http<ConsumerHistoryReport>(
      "GET",
      `/api/jsm/clusters/${enc(c)}/history/consumers/${enc(consumer)}?account=${enc(account)}&stream=${enc(stream)}`,
      undefined,
      signal,
    ),
};

// Fold the per-server JSZ replies into a single per-account / per-stream
// / per-consumer view. Every server that hosts a replica reports the asset,
// so each stream and consumer is counted once, from the report of its own
// leader (the authoritative one for state), else from the first report.
// A consumer's leader is often not its stream's leader, so consumers are
// folded on their own and attached to their stream at the end.
export function aggregateOverview(
  replies: { server: { name: string }; data: JszData }[],
): AggregatedOverview {
  const accountMap = new Map<string, AggregatedAccount>();
  const streamMap = new Map<string, AggregatedStream>(); // key: `${account}/${stream}`
  const consumerMap = new Map<string, AggregatedConsumer>(); // key: `${account}/${stream}/${name}`
  let cluster: string | undefined;
  let meta = replies[0]?.data?.meta_cluster;

  for (const r of replies) {
    const sname = r.server?.name;
    const data = r.data ?? {};
    cluster ??= meta?.name;
    meta ??= data.meta_cluster;
    for (const a of data.account_details ?? []) {
      let acct = accountMap.get(a.name);
      if (!acct) {
        acct = {
          name: a.name,
          id: a.id,
          api: a.api,
          streams: [],
          totals: { streams: 0, consumers: 0, messages: 0, bytes: 0 },
        };
        accountMap.set(a.name, acct);
      }
      for (const s of a.stream_detail ?? []) {
        const key = `${a.name}/${s.name}`;
        const entry = streamMap.get(key);
        if (!entry) {
          const fresh: AggregatedStream = {
            name: s.name,
            account: a.name,
            created: s.created,
            config: s.config,
            state: s.state,
            cluster: s.cluster,
            consumers: [],
          };
          streamMap.set(key, fresh);
          acct.streams.push(fresh);
        } else if (s.cluster?.leader && s.cluster.leader === sname) {
          entry.state = s.state;
          entry.cluster = s.cluster;
          entry.config = s.config;
        }
        for (const c of s.consumer_detail ?? []) {
          const ckey = `${key}/${c.name}`;
          const leads = c.cluster?.leader && c.cluster.leader === sname;
          if (consumerMap.has(ckey) && !leads) continue;
          consumerMap.set(ckey, {
            name: c.name,
            stream: s.name,
            account: a.name,
            config: c.config,
            created: c.created,
            cluster: c.cluster,
            num_pending: c.num_pending,
            num_ack_pending: c.num_ack_pending,
            num_redelivered: c.num_redelivered,
            num_waiting: c.num_waiting,
            delivered: c.delivered,
          });
        }
      }
    }
  }

  for (const c of consumerMap.values()) {
    streamMap.get(`${c.account}/${c.stream}`)?.consumers.push(c);
  }
  for (const acct of accountMap.values()) {
    for (const s of acct.streams) {
      acct.totals.streams++;
      acct.totals.consumers += s.consumers.length;
      acct.totals.messages += s.state?.messages ?? 0;
      acct.totals.bytes += s.state?.bytes ?? 0;
    }
  }

  const accountList = [...accountMap.values()].sort((a, b) => b.totals.streams - a.totals.streams);
  return {
    cluster: cluster ?? replies[0]?.data?.meta_cluster?.name,
    meta,
    accountList,
    totalAccounts: accountList.length,
    totalStreams: accountList.reduce((n, a) => n + a.totals.streams, 0),
    totalConsumers: accountList.reduce((n, a) => n + a.totals.consumers, 0),
    totalMessages: accountList.reduce((n, a) => n + a.totals.messages, 0),
    totalBytes: accountList.reduce((n, a) => n + a.totals.bytes, 0),
  };
}

// ---- Live tap -------------------------------------------------------------

export const tapConfig = (signal?: AbortSignal) =>
  http<TapConfig>("GET", "/api/tap/config", undefined, signal);

// TapLogin is a NATS login typed in the Tap tab, used for one tap.
export interface TapLogin {
  user: string;
  password: string;
}

export interface TapHandlers {
  onMessage: (m: TapMessage) => void;
  onStats: (s: TapStats) => void;
  onEnd: (reason: string) => void;
}

// openTap streams /api/tap/clusters/{c}/stream with fetch rather than
// EventSource: fetch exposes the status and error body of a refused tap,
// and does not reconnect by itself after the server ends the stream.
// It resolves when the stream ends; abort the signal to stop it.
export async function openTap(
  cluster: string,
  subject: string,
  type: string,
  account: string,
  login: TapLogin | null,
  signal: AbortSignal,
  h: TapHandlers,
): Promise<void> {
  const q = new URLSearchParams({ subject });
  if (type) q.set("type", type);
  if (account) q.set("account", account);
  // A typed login goes in headers, so access logs never see the password.
  const headers: Record<string, string> = login
    ? { "X-Tap-User": login.user, "X-Tap-Password": login.password }
    : {};
  const r = await fetch(`/api/tap/clusters/${enc(cluster)}/stream?${q}`, { signal, headers });
  if (!r.ok || !r.body) throw new ApiError(r.status, await readBody(r));

  const reader = r.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    const { frames, rest } = splitFrames(buf + value);
    buf = rest;
    for (const f of frames) dispatch(f, h);
  }
}

// splitFrames cuts the complete SSE frames (each ends with a blank line)
// off the front of buf and returns them with the incomplete rest.
export function splitFrames(buf: string): { frames: string[]; rest: string } {
  const frames: string[] = [];
  let rest = buf;
  let cut = rest.indexOf("\n\n");
  while (cut >= 0) {
    frames.push(rest.slice(0, cut));
    rest = rest.slice(cut + 2);
    cut = rest.indexOf("\n\n");
  }
  return { frames, rest };
}

// dispatch hands one SSE frame of a tap to its handler by event name.
// A frame with no data (a heartbeat comment) is ignored.
export function dispatch(frame: string, h: TapHandlers) {
  let event = "message";
  let data = "";
  for (const line of frame.split("\n")) {
    if (line.startsWith("event: ")) event = line.slice(7);
    else if (line.startsWith("data: ")) data += line.slice(6);
  }
  if (!data) return; // heartbeat comment
  const v: unknown = JSON.parse(data);
  if (event === "message") h.onMessage(v as TapMessage);
  else if (event === "stats") h.onStats(v as TapStats);
  else if (event === "end") h.onEnd((v as { reason?: string }).reason ?? "end");
}
