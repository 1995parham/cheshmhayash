// Demo mode: the SPA runs with no backend. This module replaces fetch and
// EventSource for /api/* with answers from a recorded, renamed snapshot
// (frontend/demo/data, copied next to the build), so the real components
// render real-looking data. Writes are refused, the overview numbers move a
// little on each tick, and the live tap plays synthetic messages.
//
// It is imported only when the bundle is built with `--mode demo`.

import type { HealthFinding, HealthReport, TapMessage } from "../types";

const DATA = `${import.meta.env.BASE_URL}data`;
const TICK_MS = 5_000;
const READ_ONLY = "This is a read-only demo: changes are turned off.";

const realFetch = window.fetch.bind(window);
const RealEventSource = window.EventSource;

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const files = new Map<string, Promise<unknown>>();

// load reads one recorded reply; the file path is the API path with the
// query folded in by the recorder.
function load(segments: string[]): Promise<unknown> {
  const url = `${DATA}/${segments.map(encodeURIComponent).join("/")}.json`;
  let p = files.get(url);
  if (!p) {
    p = realFetch(url).then((r) => (r.ok ? r.json() : undefined));
    files.set(url, p);
  }
  return p;
}

// ---- moving numbers -------------------------------------------------------

const started = Date.now();

function hash(s: string): number {
  let h = 2166136261;
  for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 16777619);
  return h >>> 0;
}

type Json = Record<string, unknown>;

function bump(obj: unknown, key: string, by: number) {
  const o = obj as Json | undefined;
  if (o && typeof o[key] === "number") o[key] = (o[key] as number) + by;
}

// jitter adds a few messages to busy streams for every tick since the page
// opened, and moves their consumers along, so the overview looks alive.
function jitter(replies: unknown): unknown {
  const ticks = Math.floor((Date.now() - started) / TICK_MS);
  const out = structuredClone(replies) as { data?: { account_details?: Json[] } }[];
  for (const rep of out) {
    for (const acct of rep.data?.account_details ?? []) {
      for (const st of (acct.stream_detail as Json[] | undefined) ?? []) {
        const state = st.state as Json | undefined;
        if (!state?.messages) continue;
        const rate = hash(String(st.name)) % 9;
        const add = rate * ticks;
        if (!add) continue;
        const size = Math.max(64, Math.round(Number(state.bytes) / Number(state.messages)));
        bump(state, "messages", add);
        bump(state, "bytes", add * size);
        bump(state, "last_seq", add);
        for (const c of (st.consumer_detail as Json[] | undefined) ?? []) {
          bump(c.delivered, "stream_seq", add);
          bump(c.delivered, "consumer_seq", add);
          bump(c.ack_floor, "stream_seq", add);
          bump(c.ack_floor, "consumer_seq", add);
        }
      }
    }
  }
  return out;
}

// ---- health ---------------------------------------------------------------

async function health(cluster: string, q: URLSearchParams): Promise<Response> {
  const idle = q.get("min_idle") || "24h";
  const minPending = Number(q.get("min_pending") || "1");
  const rep = (await load(["api", "jsm", "clusters", cluster, `health@${idle}`])) as
    | (HealthReport & { min_pending?: number })
    | undefined;
  if (!rep) return json({ message: `no snapshot for min_idle=${idle}` }, 404);
  const findings = rep.findings.filter(
    (f: HealthFinding) => f.kind !== "stale_consumer" || (f.pending ?? 0) >= minPending,
  );
  const count = (s: string) => findings.filter((f) => f.severity === s).length;
  return json({
    ...rep,
    findings,
    min_pending: minPending,
    updated: new Date().toISOString(),
    summary: {
      ...rep.summary,
      critical: count("critical"),
      warning: count("warning"),
      info: count("info"),
    },
  });
}

// ---- live tap -------------------------------------------------------------

const TAP_SUBJECTS: { subject: string; type?: string; make: (n: number) => unknown }[] = [
  {
    subject: "orders.created",
    type: "shop:shop.v1.OrderCreated",
    make: (n) => ({
      orderId: `ord_${100200 + n}`,
      customerId: `cus_${(n * 37) % 9000}`,
      items: (n % 4) + 1,
      total: { currency: "EUR", units: 12 + (n % 80) },
    }),
  },
  {
    subject: "orders.packed",
    type: "shop:shop.v1.OrderPacked",
    make: (n) => ({
      orderId: `ord_${100180 + n}`,
      warehouse: ["north", "south", "east"][n % 3],
      packedBy: `picker-${n % 12}`,
    }),
  },
  {
    subject: "courier.status",
    make: (n) => ({
      courier: `cr_${n % 40}`,
      status: ["idle", "en_route", "delivering"][n % 3],
      battery: 30 + (n % 70),
    }),
  },
  {
    subject: "payments.captured",
    type: "pay:pay.v1.PaymentCaptured",
    make: (n) => ({
      paymentId: `pay_${7700 + n}`,
      orderId: `ord_${100170 + n}`,
      method: n % 2 ? "card" : "wallet",
    }),
  },
  { subject: "audit.log", make: (n) => `user u${n % 9} opened order ord_${100100 + n}` },
];

function matches(pattern: string, subject: string): boolean {
  const p = pattern.split(".");
  const s = subject.split(".");
  for (let i = 0; i < p.length; i++) {
    if (p[i] === ">") return s.length > i;
    if (i >= s.length || (p[i] !== "*" && p[i] !== s[i])) return false;
  }
  return p.length === s.length;
}

function tap(q: URLSearchParams, signal: AbortSignal | null | undefined): Response {
  const subject = q.get("subject") || ">";
  const pool = TAP_SUBJECTS.filter((t) => matches(subject, t.subject));
  const enc = new TextEncoder();
  let timer = 0;
  let stats = 0;
  const body = new ReadableStream<Uint8Array>({
    start(ctl) {
      let seq = 0;
      let sent = 0;
      let received = 0;
      const frame = (event: string, data: unknown) =>
        ctl.enqueue(enc.encode(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`));
      const stop = (reason: string) => {
        window.clearInterval(timer);
        window.clearInterval(stats);
        try {
          frame("end", { reason });
          ctl.close();
        } catch {
          // the reader is already gone
        }
      };
      timer = window.setInterval(() => {
        received++;
        const t = pool[seq % pool.length];
        if (!t) return;
        const payload = t.make(seq);
        const text = typeof payload === "string" ? payload : JSON.stringify(payload);
        const msg: TapMessage = {
          seq: ++seq,
          time: new Date().toISOString(),
          subject: t.subject,
          size: text.length,
          format: t.type ? "protobuf" : typeof payload === "string" ? "text" : "json",
          type: t.type,
          payload,
        };
        sent++;
        frame("message", msg);
        if (seq >= 300) stop("demo limit of 300 messages");
      }, 400);
      stats = window.setInterval(
        () => frame("stats", { received, sent, skipped: 0, dropped: 0 }),
        1000,
      );
      signal?.addEventListener("abort", () => stop("stopped"));
    },
    cancel() {
      window.clearInterval(timer);
      window.clearInterval(stats);
    },
  });
  return new Response(body, { headers: { "Content-Type": "text/event-stream" } });
}

// ---- trend history ------------------------------------------------------
// Synthetic, deterministic trend data for the /history endpoints: the
// same resource identity always yields the same shape, values drift with
// wall-clock time like the jittered overview, and points are anchored to
// 10s buckets so consecutive polls extend one coherent series. Identities
// come from the recorded overview fixture, so the Trends tab shows the
// same streams/consumers as the other tabs.

const HISTORY_WINDOW_MS = 15 * 60_000;
const HISTORY_STEP_MS = 10_000;
const HISTORY_POINTS = HISTORY_WINDOW_MS / HISTORY_STEP_MS + 1;

type Pt = [number, number, number];

// historyPoints builds a [t, v1, v2] series over the last 15 minutes.
function historyPoints(f: (minutes: number) => [number, number]): Pt[] {
  const now = Date.now();
  const end = Math.floor(now / HISTORY_STEP_MS) * HISTORY_STEP_MS;
  const out: Pt[] = [];
  for (let i = HISTORY_POINTS - 1; i >= 0; i--) {
    const t = end - i * HISTORY_STEP_MS;
    const m = (t - (end - HISTORY_WINDOW_MS)) / 60_000; // 0..15 minutes
    const [a, b] = f(m);
    out.push([t, a, b]);
  }
  return out;
}

function coverage() {
  const now = Date.now();
  const end = Math.floor(now / HISTORY_STEP_MS) * HISTORY_STEP_MS;
  return {
    from: new Date(end - HISTORY_WINDOW_MS).toISOString(),
    to: new Date(end).toISOString(),
    samples: HISTORY_POINTS,
    samples_expected: HISTORY_POINTS - 1,
    partial_samples: 0,
    error_samples: 0,
    gaps: 0,
    largest_gap_seconds: 0,
    evicted_series: 0,
    complete: true,
  };
}

interface Identity {
  account: string;
  stream: string;
  consumer: string;
}

// fixtureIdentities folds the recorded overview to unique resources.
async function fixtureIdentities(cluster: string): Promise<{
  consumers: Identity[];
  streams: { account: string; stream: string; messages: number; by: number }[];
  servers: string[];
}> {
  const rep = (await load(["api", "jsm", "clusters", cluster, "overview"])) as
    | { server: { name: string }; data: { account_details?: Json[] } }[]
    | undefined;
  const consumers = new Map<string, Identity>();
  const streams = new Map<
    string,
    { account: string; stream: string; messages: number; by: number }
  >();
  const servers: string[] = [];
  for (const r of rep ?? []) {
    if (r.server?.name) servers.push(r.server.name);
    for (const a of r.data?.account_details ?? []) {
      for (const s of (a.stream_detail as Json[] | undefined) ?? []) {
        const sk = `${a.name}/${String(s.name)}`;
        const state = (s.state ?? {}) as Json;
        if (!streams.has(sk)) {
          streams.set(sk, {
            account: String(a.name),
            stream: String(s.name),
            messages: Number(state.messages ?? 0),
            by: Math.round(Number(state.bytes ?? 0)),
          });
        }
        for (const c of (s.consumer_detail as Json[] | undefined) ?? []) {
          const ck = `${sk}/${String(c.name)}`;
          if (!consumers.has(ck)) {
            consumers.set(ck, {
              account: String(a.name),
              stream: String(s.name),
              consumer: String(c.name),
            });
          }
        }
      }
    }
  }
  return { consumers: [...consumers.values()], streams: [...streams.values()], servers };
}

// backlogShape is one consumer's deterministic growth model. Counts stay
// non-negative integers like the real NATS counters — hash bit-shifts
// must be unsigned (`>>` above 2^31 goes negative and % keeps the sign).
function backlogShape(cluster: string, id: Identity) {
  const h = hash(`${cluster}/${id.account}/${id.stream}/${id.consumer}`);
  const pendingRate = (h % 40) / 10 + 0.4; // per minute
  const ackRate = ((h >>> 5) % 25) / 10;
  const pending0 = h % 300;
  const ack0 = (h >>> 3) % 200;
  const resets = h % 7 === 0 ? [Date.now() - HISTORY_WINDOW_MS / 2] : [];
  return {
    pendingRate,
    ackRate,
    resets,
    f: (m: number): [number, number] => {
      const wobble = Math.sin(m / 2 + (h % 10)) * (pendingRate / 3);
      let pending: number;
      let ack: number;
      if (resets.length > 0 && m < 7.5) {
        pending = pending0 + pendingRate * m;
        ack = ack0 + ackRate * m;
      } else {
        const base = resets.length > 0 ? pending0 / 3 : pending0;
        const ackBase = resets.length > 0 ? ack0 / 2 : ack0;
        pending = base + pendingRate * (resets.length > 0 ? m - 7.5 : m) + wobble;
        ack = ackBase + ackRate * m;
      }
      return [Math.max(0, Math.round(pending)), Math.max(0, Math.round(ack))];
    },
  };
}

async function historyReport(cluster: string): Promise<Response> {
  const { consumers, streams } = await fixtureIdentities(cluster);
  const picked = consumers.slice(0, 12).map((id) => ({ id, shape: backlogShape(cluster, id) }));
  picked.sort(
    (a, b) => b.shape.pendingRate + b.shape.ackRate - (a.shape.pendingRate + a.shape.ackRate),
  );
  const top = picked.slice(0, 5).map(({ id, shape }) => {
    const end = shape.f(15);
    return {
      account: id.account,
      stream: id.stream,
      consumer: id.consumer,
      backlog_per_min: shape.pendingRate + shape.ackRate,
      pending_per_min: shape.pendingRate,
      ack_pending_per_min: shape.ackRate,
      pending: Math.round(end[0]),
      ack_pending: Math.round(end[1]),
      observed_seconds: 900,
      points: HISTORY_POINTS,
      reset: shape.resets.length > 0,
    };
  });

  const totalMsgs = streams.reduce((n, s) => n + s.messages, 0);
  const totalBy = streams.reduce((n, s) => n + s.by, 0);
  return json({
    cluster,
    generated: new Date().toISOString(),
    window_seconds: 900,
    sample_period_seconds: 10,
    coverage: coverage(),
    storage: {
      labels: ["messages", "bytes"],
      points: historyPoints((m) => [
        Math.round(totalMsgs * (0.9 + m / 150)),
        Math.round(totalBy * (0.9 + m / 150)),
      ]),
    },
    assets: {
      labels: ["streams", "consumers"],
      points: historyPoints((m) => [streams.length, streams.length * 4 + Math.round(m / 3)]),
    },
    top_pending_growth: top,
  });
}

async function historyConsumers(
  cluster: string,
  consumer: string,
  q: URLSearchParams,
): Promise<Response> {
  const id: Identity = {
    account: q.get("account") ?? "",
    stream: q.get("stream") ?? "",
    consumer,
  };
  const shape = backlogShape(cluster, id);
  return json({
    account: id.account,
    stream: id.stream,
    consumer: id.consumer,
    coverage: coverage(),
    backlog: {
      labels: ["num_pending", "num_ack_pending"],
      points: historyPoints(shape.f),
      resets: shape.resets.map((t) => Math.floor(t / HISTORY_STEP_MS) * HISTORY_STEP_MS),
    },
    growth: {
      account: id.account,
      stream: id.stream,
      consumer: id.consumer,
      backlog_per_min: shape.pendingRate + shape.ackRate,
      pending_per_min: shape.pendingRate,
      ack_pending_per_min: shape.ackRate,
      pending: Math.round(shape.f(15)[0]),
      ack_pending: Math.round(shape.f(15)[1]),
      observed_seconds: 900,
      points: HISTORY_POINTS,
      reset: shape.resets.length > 0,
    },
  });
}

async function historyStreams(
  cluster: string,
  stream: string,
  q: URLSearchParams,
): Promise<Response> {
  const account = q.get("account") ?? "";
  const { streams } = await fixtureIdentities(cluster);
  const s = streams.find((x) => x.account === account && x.stream === stream) ?? {
    account,
    stream,
    messages: 1000,
    by: 1_000_000,
  };
  const h = hash(`${account}/${stream}`);
  const rate = (h % 20) / 40;
  return json({
    account,
    stream,
    coverage: coverage(),
    storage: {
      labels: ["messages", "bytes"],
      points: historyPoints((m) => [
        Math.round(s.messages * (0.92 + (m / 150) * (1 + rate))),
        Math.round(s.by * (0.92 + (m / 150) * (1 + rate))),
      ]),
      resets: [],
    },
  });
}

async function historyServers(cluster: string): Promise<Response> {
  const { servers } = await fixtureIdentities(cluster);
  return json({
    cluster,
    coverage: coverage(),
    generated: new Date().toISOString(),
    servers: servers.map((name) => {
      const h = hash(name);
      const base = (h % 50) / 10 + 0.5;
      return {
        server: name,
        api_rate: {
          labels: ["req_per_sec", "err_per_sec"],
          points: historyPoints((m) => [
            base + Math.sin(m / 2 + (h % 6)) * 0.6,
            Math.max(0, ((h >>> 7) % 5) / 20 + Math.sin(m / 3) * 0.1),
          ]),
        },
        api_totals: {
          labels: ["api_total", "api_errors"],
          points: historyPoints((m) => [Math.round(10_000 * m), Math.round(3 * m)]),
        },
        traffic: {
          available: false,
          reason:
            "NATS traffic rates and active connections are not part of the $SYS.REQ.SERVER.PING.JSZ overview snapshot; charting them would require extra VARZ/CONNZ monitoring requests, which this feature does not make. Shown instead: JetStream API request rates derived from the same snapshot.",
        },
      };
    }),
  });
}

// ---- router ---------------------------------------------------------------

async function route(url: URL, method: string, signal?: AbortSignal | null): Promise<Response> {
  const segs = url.pathname
    .slice(url.pathname.indexOf("/api/") + 1)
    .split("/")
    .map(decodeURIComponent);
  const path = segs.join("/");
  // /api/{admin,jsm,tap}/clusters/{cluster}/…
  const cluster = segs[3] ?? "";

  if (path.startsWith("api/auth/")) return json({ message: "auth is off in the demo" }, 404);
  if (method !== "GET") return json({ message: READ_ONLY }, 403);

  if (path === "api/tap/config") {
    return json({
      allow: [">"],
      max_rate: 50,
      max_duration_seconds: 120,
      can_tap: true,
      custom_login: true,
      clusters: [
        { name: "billing", login_account: "$SYS", accounts: [] },
        { name: "primary", login_account: "APP", accounts: ["audit"] },
      ],
      schemas: {
        type_header: "Proto-Type",
        sources: [
          {
            name: "shop",
            type: "descriptor_set",
            path: "/schemas/shop.binpb",
            repository: "https://github.com/example/shop-proto",
            messages: 14,
          },
          { name: "pay", type: "proto_dir", path: "/schemas/pay/proto", messages: 6 },
        ],
        subjects: [
          { match: "orders.created", message: "shop:shop.v1.OrderCreated" },
          { match: "orders.packed", message: "shop:shop.v1.OrderPacked" },
          { match: "payments.captured", message: "pay:pay.v1.PaymentCaptured" },
        ],
      },
    });
  }
  if (segs[1] === "tap" && segs[4] === "stream") return tap(url.searchParams, signal);

  if (segs[1] === "jsm" && segs[4] === "health") return health(cluster, url.searchParams);

  if (segs[1] === "jsm" && segs[4] === "history") {
    const rest = segs.slice(5);
    if (rest.length === 0) return historyReport(cluster);
    if (rest[0] === "servers") return historyServers(cluster);
    if (rest[0] === "streams" && rest[1]) return historyStreams(cluster, rest[1], url.searchParams);
    if (rest[0] === "consumers" && rest[1])
      return historyConsumers(cluster, rest[1], url.searchParams);
    return json({ message: "unknown history resource" }, 404);
  }

  const data = await load(segs);
  if (data === undefined) {
    return json({ message: "This view is not part of the demo snapshot." }, 404);
  }
  if (segs[1] === "jsm" && segs[4] === "overview") return json(jitter(data));
  return json(data);
}

window.fetch = (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  const req = input instanceof Request ? input : null;
  const url = new URL(req ? req.url : String(input), window.location.href);
  if (!url.pathname.includes("/api/")) return realFetch(input, init);
  const method = (init?.method || req?.method || "GET").toUpperCase();
  return route(url, method, init?.signal ?? req?.signal);
};

// ---- overview stream ------------------------------------------------------

class DemoEventSource extends EventTarget {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSED = 2;
  readonly CONNECTING = 0;
  readonly OPEN = 1;
  readonly CLOSED = 2;
  readyState = 0;
  readonly url: string;
  readonly withCredentials = false;
  onopen: ((e: Event) => void) | null = null;
  onmessage: ((e: MessageEvent) => void) | null = null;
  onerror: ((e: Event) => void) | null = null;
  private timer = 0;

  constructor(url: string | URL) {
    super();
    this.url = String(url);
    const u = new URL(this.url, window.location.href);
    window.setTimeout(() => {
      this.readyState = 1;
      this.emit(new Event("open"));
      const send = () =>
        route(new URL(u.pathname.replace(/\/stream$/, ""), u), "GET")
          .then((r) => r.text())
          .then(
            (data) => this.readyState === 1 && this.emit(new MessageEvent("message", { data })),
          );
      void send();
      this.timer = window.setInterval(send, TICK_MS);
    }, 50);
  }

  private emit(e: Event) {
    this.dispatchEvent(e);
    const h =
      e.type === "open" ? this.onopen : e.type === "message" ? this.onmessage : this.onerror;
    h?.call(this, e as MessageEvent);
  }

  close() {
    this.readyState = 2;
    window.clearInterval(this.timer);
  }
}

window.EventSource = ((url: string | URL, init?: EventSourceInit) =>
  String(url).includes("/overview/stream")
    ? new DemoEventSource(url)
    : new RealEventSource(url, init)) as unknown as typeof EventSource;
Object.assign(window.EventSource, { CONNECTING: 0, OPEN: 1, CLOSED: 2 });

// ---- ribbon ---------------------------------------------------------------

const ribbon = document.createElement("div");
ribbon.className = "demo-ribbon";
ribbon.innerHTML =
  'Live demo: a read-only snapshot of a production cluster with renamed data. <a href="../">Read the docs</a>';
// ?clean hides the ribbon for screenshots.
if (!new URLSearchParams(window.location.search).has("clean")) document.body.prepend(ribbon);
