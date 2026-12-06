// Wire types — kept loose because the responses are NATS server payloads
// that we pass through as-is. Only fields we actually render are typed.

export interface ServerInfo {
  id: string;
  name: string;
  cluster?: string;
  ver?: string;
  jetstream?: boolean;
  host?: string;
  flags?: number;
  seq?: number;
  time?: string;
}

export interface MetaCluster {
  name?: string;
  leader?: string;
  cluster_size?: number;
  pending?: number;
}

export interface StatsZ {
  connections?: number;
  total_connections?: number;
  num_subscriptions?: number;
  subscriptions?: number;
  in_msgs?: number;
  out_msgs?: number;
  in_bytes?: number;
  out_bytes?: number;
  slow_consumers?: number;
  cpu?: number;
  mem?: number;
  cores?: number;
  gomaxprocs?: number;
  active_accounts?: number;
  active_servers?: number;
  jetstream?: {
    config?: Record<string, unknown>;
    meta?: MetaCluster;
    stats?: Record<string, unknown>;
  };
}

export interface PingReply {
  server: ServerInfo;
  statsz?: StatsZ;
  data?: Record<string, unknown>;
}

export interface VarzReply {
  server_name?: string;
  server_id?: string;
  version?: string;
  go?: string;
  git_commit?: string;
  uptime?: string;
  host?: string;
  port?: number;
  max_payload?: number;
  max_connections?: number;
  connections?: number;
  total_connections?: number;
  routes?: number;
  leafnodes?: number;
  in_msgs?: number;
  out_msgs?: number;
  in_bytes?: number;
  out_bytes?: number;
  slow_consumers?: number;
  cpu?: number;
  mem?: number;
  config_load_time?: string;
  jetstream?: { config?: Record<string, unknown> };
}

export interface ConnzReply {
  num_connections?: number;
  total?: number;
  offset?: number;
  connections?: Conn[];
}
export interface Conn {
  cid: number;
  name?: string;
  account?: string;
  ip?: string;
  port?: number;
  subscriptions?: number;
  in_msgs?: number;
  out_msgs?: number;
  idle?: string;
}

export interface JszData {
  memory?: number;
  storage?: number;
  reserved_memory?: number;
  reserved_storage?: number;
  accounts?: number;
  ha_assets?: number;
  api?: { total?: number; errors?: number; level?: number };
  meta_cluster?: MetaCluster;
  account_details?: JszAccount[];
}
export interface JszAccount {
  name: string;
  id?: string;
  memory?: number;
  storage?: number;
  api?: { total?: number; errors?: number; level?: number };
  stream_detail?: JszStream[];
}
export interface JszStream {
  name: string;
  created?: string;
  cluster?: StreamCluster;
  config?: StreamConfig;
  state?: StreamState;
  consumer_detail?: ConsumerDetail[] | null;
}
export interface StreamCluster {
  name?: string;
  raft_group?: string;
  leader?: string;
  replicas?: {
    name: string;
    current: boolean;
    active?: number;
    peer?: string;
  }[];
}
export interface StreamConfig {
  name: string;
  subjects?: string[];
  storage?: string;
  retention?: string;
  discard?: string;
  num_replicas?: number;
  max_msgs?: number;
  max_bytes?: number;
  max_age?: number;
  max_msg_size?: number;
  [key: string]: unknown;
}
export interface StreamState {
  messages?: number;
  bytes?: number;
  first_seq?: number;
  last_seq?: number;
  first_ts?: string;
  last_ts?: string;
  consumer_count?: number;
}
export interface ConsumerDetail {
  name?: string;
  config?: ConsumerConfig;
  created?: string;
  cluster?: { leader?: string };
  num_pending?: number;
  num_ack_pending?: number;
  num_redelivered?: number;
  num_waiting?: number;
  delivered?: { consumer_seq?: number; stream_seq?: number };
  ack_floor?: { consumer_seq?: number; stream_seq?: number };
}
export interface ConsumerConfig {
  durable_name?: string;
  name?: string;
  deliver_subject?: string;
  filter_subject?: string;
  filter_subjects?: string[];
  ack_policy?: string;
  max_deliver?: number;
}

export interface HealthzReply {
  status: string;
  error?: string;
  statusz?: Record<string, unknown>;
}

export interface ApiErrorBody {
  message: string;
}

export interface JsApiError {
  error?: {
    code: number;
    err_code: number;
    description?: string;
  };
}

// Cluster-wide JS aggregation (computed client-side from overview replies).
export interface AggregatedOverview {
  cluster?: string;
  meta?: MetaCluster;
  accountList: AggregatedAccount[];
  totalAccounts: number;
  totalStreams: number;
  totalConsumers: number;
  totalMessages: number;
  totalBytes: number;
}
export interface AggregatedAccount {
  name: string;
  id?: string;
  api?: { total?: number; errors?: number };
  streams: AggregatedStream[];
  totals: {
    streams: number;
    consumers: number;
    messages: number;
    bytes: number;
  };
}
export interface AggregatedStream {
  name: string;
  account: string;
  created?: string;
  config?: StreamConfig;
  state?: StreamState;
  cluster?: StreamCluster;
  consumers: AggregatedConsumer[];
}
export interface AggregatedConsumer {
  name?: string;
  stream: string;
  account: string;
  config?: ConsumerConfig;
  created?: string;
  cluster?: {
    leader?: string;
    replicas?: { name: string; current: boolean }[];
  };
  num_pending?: number;
  num_ack_pending?: number;
  num_redelivered?: number;
  num_waiting?: number;
  delivered?: { consumer_seq?: number; stream_seq?: number };
}

// ---- Overview history ---------------------------------------------------
//
// Bounded, per-cluster time series extracted from the overview refreshes
// the backend performs anyway (see internal/history). Points are
// [unix_ms, v1, v2]; which two values a series carries is in `labels`.

export interface HistorySeries {
  labels: [string, string];
  points: [number, number, number][];
  resets?: number[]; // unix ms boundaries where the resource was recreated
}

export interface HistoryCoverage {
  from?: string;
  to?: string;
  samples: number;
  samples_expected: number;
  partial_samples: number;
  error_samples: number;
  gaps: number;
  largest_gap_seconds: number;
  evicted_series: number;
  complete: boolean;
  notes?: string[];
}

export interface HistoryGrowth {
  account: string;
  stream: string;
  consumer: string;
  backlog_per_min: number;
  pending_per_min: number;
  ack_pending_per_min: number;
  pending: number;
  ack_pending: number;
  observed_seconds: number;
  points: number;
  reset: boolean;
}

export interface HistoryReport {
  cluster: string;
  generated: string;
  window_seconds: number;
  sample_period_seconds: number;
  coverage: HistoryCoverage;
  storage?: HistorySeries;
  assets?: HistorySeries;
  top_pending_growth: HistoryGrowth[];
}

export interface StreamHistoryReport {
  account: string;
  stream: string;
  coverage: HistoryCoverage;
  storage: HistorySeries;
}

export interface ConsumerHistoryReport {
  account: string;
  stream: string;
  consumer: string;
  coverage: HistoryCoverage;
  backlog: HistorySeries;
  growth: HistoryGrowth;
}

export interface TrafficAvailability {
  available: boolean;
  reason?: string;
}

export interface ServerHistoryEntry {
  server: string;
  api_rate: HistorySeries;
  api_totals: HistorySeries;
  traffic: TrafficAvailability;
}

export interface ServersHistoryReport {
  cluster: string;
  coverage: HistoryCoverage;
  servers: ServerHistoryEntry[];
  generated: string;
}

// ---- Live tap ------------------------------------------------------------

export interface TapConfig {
  allow: string[];
  max_rate: number;
  max_duration_seconds: number;
  can_tap: boolean;
  // The Tap tab may take a NATS user and password ([tap] custom_login).
  custom_login: boolean;
  schemas: TapSchemas;
  clusters: TapClusterLogin[];
}

// The accounts a tap on one cluster can subscribe in. A subscription sees
// only the messages of the account its login is in.
export interface TapClusterLogin {
  name: string;
  // The account of the cluster's own login; "" when the server did not say.
  login_account: string;
  // The cluster's tap accounts, by name.
  accounts: string[];
}

export interface TapSchemas {
  // The header that names a payload's type; "" when header lookup is off.
  type_header: string;
  sources: TapSchemaSource[];
  subjects: { match: string; message: string }[];
}

export interface TapSchemaSource {
  name: string;
  type: string;
  path: string;
  repository?: string;
  messages: number;
  skipped?: number;
}

export type TapFormat = "protobuf" | "json" | "text" | "protowire" | "binary" | "empty";

export interface TapMessage {
  seq: number;
  time: string;
  subject: string;
  reply?: string;
  size: number;
  headers?: Record<string, string[]>;
  format: TapFormat;
  type?: string;
  notes?: string[];
  payload: unknown;
}

export interface TapStats {
  received: number;
  sent: number;
  skipped: number;
  dropped: number;
}

// ---- Health --------------------------------------------------------------

export type HealthSeverity = "critical" | "warning" | "info";

export type HealthKind =
  | "stale_consumer"
  | "ack_pending_full"
  | "no_leader"
  | "replica_offline"
  | "replica_lagging"
  | "unlimited_stream"
  | "near_limit"
  | "under_replicated"
  | "ghost_peer"
  | "lagging_peer";

export interface HealthFinding {
  kind: HealthKind;
  severity: HealthSeverity;
  account?: string;
  stream?: string;
  consumer?: string;
  peer?: string;
  message: string;
  pending?: number;
  idle?: number; // nanoseconds
  renamed_to?: string;
  managed?: string;
}

export interface HealthPeer {
  peer: string;
  health: "OK" | "LAGGING" | "GHOST";
  groups: number;
  offline: number;
  current: number;
  leads: number;
  sample?: string[];
}

export interface HealthServerLoad {
  server: string;
  leads: number;
  replicas: number;
}

export interface HealthReport {
  summary: {
    critical: number;
    warning: number;
    info: number;
    streams: number;
    consumers: number;
  };
  findings: HealthFinding[];
  peers: HealthPeer[] | null;
  placement: HealthServerLoad[] | null;
  updated: string;
  min_idle: string;
  min_pending: number;
}
