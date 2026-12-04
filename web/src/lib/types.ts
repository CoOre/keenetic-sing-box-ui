export interface Paths {
  opt: string;
  opkg: string;
  sing_box_bin: string;
  sing_box_config: string;
  sing_box_log: string;
  sing_box_cache: string;
  sing_box_init: string;
  ui_config_dir: string;
  ui_tls_dir: string;
}

export interface SystemInfo {
  os: string;
  arch: string;
  paths: Paths;
  entware?: { opkg_path: string };
  sing_box?: { path: string; version?: string };
  service: { init_path: string; present: boolean; enabled: boolean; running: boolean };
}

export interface InstallStatus {
  installed: boolean;
  path?: string;
  version?: string;
  entware: boolean;
  min_version: string; // oldest supported sing-box
  outdated?: boolean; // installed version is below min_version
}

export interface ServiceResult {
  action: string;
  result: { stdout: string; stderr: string };
  enabled: boolean;
}

export interface CheckResult {
  ok: boolean;
  stdout?: string;
  stderr?: string;
  errors?: string[];
}

export interface LogsResult {
  path: string;
  lines: string[];
}

// Clash API shapes (subset we use).
export interface ClashProxyNode {
  history?: { time: string; delay: number }[];
  name: string;
  type: string;
  now?: string;
  all?: string[];
  udp?: boolean;
}

export interface ClashProxies {
  proxies: Record<string, ClashProxyNode>;
}

export interface ClashTraffic {
  up: number;
  down: number;
}

// Snapshot of GET /connections (sing-box clash API without websocket upgrade).
export interface ClashConnMeta {
  network: string; // "tcp" | "udp"
  type?: string;
  sourceIP: string;
  destinationIP: string;
  sourcePort: string;
  destinationPort: string;
  host?: string; // sniffed domain (TLS SNI / HTTP Host)
  inboundName?: string;
  process?: string;
  processPath?: string;
}

export interface ClashConnection {
  id: string;
  metadata: ClashConnMeta;
  upload: number;
  download: number;
  start: string; // RFC3339
  chains: string[]; // chains[0] — конечный outbound, последний — точка входа
  rule: string;
  rulePayload?: string;
}

export interface ClashConnectionsSnapshot {
  downloadTotal: number;
  uploadTotal: number;
  connections?: ClashConnection[] | null;
  memory?: number;
}

export interface BackupMeta {
  name: string;
  timestamp: string;
  bytes: number;
}

export interface Server {
  id?: string;
  primary?: boolean; // read-only: managed via serverSetPrimary
  tag?: string; // read-only: outbound tag in the generated config
  sub_id?: string; // read-only: set when the server comes from a subscription
  name: string;
  type: ServerType;
  server: string;
  server_port: number;
  uuid?: string;
  password?: string;
  method?: string;
  alter_id?: number;
  flow?: string;
  tls?: boolean;
  sni?: string;
  alpn?: string[];
  fingerprint?: string;
  insecure?: boolean;
  public_key?: string;
  short_id?: string;
  network?: string;
  ws_path?: string;
  ws_host?: string;
  grpc_service_name?: string;
  // hysteria2
  server_ports?: string[];
  hop_interval?: string;
  up_mbps?: number;
  down_mbps?: number;
  obfs_password?: string;
  // tuic
  congestion_control?: string;
  udp_relay_mode?: string;
  zero_rtt_handshake?: boolean;
  disable_sni?: boolean;
}

// A chain: traffic enters through hops[0] and each next server is dialed
// through the previous one (sing-box detour); the last hop is the exit.
export interface Chain {
  id?: string;
  name: string;
  hops: string[]; // server IDs, entry first
  primary?: boolean; // read-only: managed via serverSetPrimary
  tag?: string; // read-only: the chain's outbound tag in the generated config
  missing?: string[]; // read-only: hop IDs whose servers are gone
  broken?: boolean; // read-only: left out of the config
}

export interface ServersState {
  servers: Server[];
  chains: Chain[];
  max_chain_hops: number; // the backend's chain length limit
  selected?: string; // live "proxy" selector: server tag, "auto" or "direct"
  auto_now?: string; // server urltest picked, when selected === "auto"
}

export interface ServerPrimaryResult {
  selected: string;
  live: boolean;
  live_error?: string;
}

export type ServerType = "vless" | "trojan" | "shadowsocks" | "vmess" | "hysteria2" | "tuic" | "anytls";

export interface ServersApplyResult {
  check: CheckResult;
  applied: boolean;
  backup?: string;
  servers: number;
  firewall_mode?: string;
  firewall_error?: string;
  warnings?: string[]; // non-fatal, e.g. chains skipped for a missing server
  syntax_error?: CustomSyntaxError; // JSON syntax error in custom.json
  restart?: { stdout: string; stderr: string }; // set when a restart was requested
  restart_error?: string;
}

// Position of a JSON syntax error in custom.json (1-based).
export interface CustomSyntaxError {
  line: number;
  col: number;
  message: string;
}

export interface CustomConfig {
  content: string;
  exists: boolean;
  path: string;
}

export interface URLTestOptions {
  url: string;
  interval: string;
  tolerance: number;
}

export interface SingboxSettings {
  inbound_mode: "tun" | "socks" | "tproxy" | "redirect";
  inbound_port: number;
  tun_stack: string;
  tun_mtu: number;
  // Transparent-routing (tproxy/redirect) settings.
  policy_name?: string;
  exclude_cidr?: string[];
  route_domains?: string[];
  route_cidr?: string[];
  reject_cidr?: string[];
  use_conntrack?: boolean;
  // Auto-update toggles + check interval.
  auto_update_singbox?: boolean;
  auto_update_ui?: boolean;
  update_check_hours?: number;
  // Owned by /api/urltest; ignored by PUT /api/settings.
  urltest?: URLTestOptions;
  // Owned by /api/dns; ignored by PUT /api/settings.
  dns?: DNSOptions;
}

export interface DNSServer {
  tag: string;
  address: string; // 8.8.8.8 | tls://… | https://…/dns-query | h3://… | quic://… | dhcp://auto | local
  detour: "direct" | "proxy";
}

export interface DNSRule {
  domains: string[];
  server: string;
  backups?: string[];
}

export interface DNSOptions {
  servers: DNSServer[];
  final: string;
  final_backups?: string[];
  proxied_server: string;
  proxied_backups?: string[];
  rules: DNSRule[] | null;
  strategy: "ipv4_only" | "prefer_ipv4" | "prefer_ipv6" | "ipv6_only";
  intercept_clients: boolean;
  port: number;
  failover_timeout?: number; // seconds per non-last server of a chain
}

export interface DNSPreset {
  category: string;
  name: string;
  tag: string;
  address: string;
  note?: string;
  proxy?: boolean; // blocked directly in RU → "Через VPN" on by default
}

export interface DNSState {
  dns: DNSOptions;
  presets: DNSPreset[];
  inbound_mode: SingboxSettings["inbound_mode"];
}

export interface DNSLookupServer {
  tag: string;
  address: string; // "local" for the router's resolver
  proxy: boolean;
  ips: string[];
  ms: number;
  status: "ok" | "blocked" | "nxdomain" | "error" | "not_applied";
  error?: string;
  used: boolean; // this server's answer is what the chain returns
}

export interface DNSLookupResult {
  ips: string[];
  ms: number;
  error?: string;
  chain?: string; // "Основной DNS" | "Заблокированные сайты" | "Правило N"
  servers?: DNSLookupServer[];
}

export interface UpdateComponent {
  current?: string;
  latest?: string;
  available: boolean;
  error?: string;
  min?: string; // sing-box: minimum supported version
  outdated?: boolean; // sing-box: current is below min — update required
}

export interface UpdateStatus {
  sing_box: UpdateComponent;
  ui: UpdateComponent;
  checked_at: string; // zero time => never checked yet
  checking?: boolean;
  updating?: string; // "singbox" | "ui" while an install runs
  last_result?: string; // outcome of the most recent detached install
  last_error?: string;
}

export interface ReleaseNotes {
  version: string;
  date?: string; // YYYY-MM-DD
  notes: string; // Markdown
  url?: string;
}

// GET /api/update/changelog: versions after the installed one (newer=true,
// newest first), else one release — the installed version itself
// (installed=true) or the newest one before it.
export interface UpdateChangelog {
  target: "singbox" | "ui";
  current?: string;
  newer: boolean;
  installed: boolean;
  releases: ReleaseNotes[];
  url: string; // full changelog page
}

export interface UpdateStatusResp {
  status: UpdateStatus;
  auto_update_singbox: boolean;
  auto_update_ui: boolean;
  update_check_hours: number;
}

export interface KeeneticPolicy {
  id: string;
  description: string;
  mark: string;
}

// --- subscriptions (/api/subs) ---

export interface SubUserInfo {
  upload?: number;
  download?: number;
  total?: number;
  expire?: number; // unix seconds
}

export interface Subscription {
  id: string;
  name: string;
  url: string;
  interval: number; // minutes
  enabled: boolean;
  auto_apply: boolean;
  user_agent?: string;
  hwid_enabled?: boolean;
  hwid?: string;
  last_fetch?: string;
  last_error?: string;
  last_count: number;
  skipped?: number;
  via?: "direct" | "proxy";
  info?: SubUserInfo;
}

export interface SubInput {
  name: string;
  url: string;
  interval: number;
  enabled?: boolean;
  auto_apply: boolean;
  user_agent?: string;
  hwid_enabled?: boolean;
  hwid?: string;
}

export interface SubRefreshResult {
  subscription: Subscription;
  changed: boolean;
  apply?: ServersApplyResult;
  apply_error?: string;
  warnings?: string[]; // what this refresh broke: the primary server, chains through a dropped server
  state_error?: string; // servers synced, but the subscription's own state wasn't saved
}

// DELETE /api/servers|chains|subs/{id}: what the deletion breaks (with
// ?dry_run=1, would break): the primary pick, chains through a deleted server.
export interface DeleteResult {
  warnings?: string[];
}

export interface ListSource {
  id: string;
  url: string;
  type: "auto" | "domains" | "cidr";
  interval: number; // minutes
  enabled: boolean;
  last_fetch?: string;
  last_count: number;
  last_error?: string;
  domains?: string[];
  cidrs?: string[];
}

// --- route trace (/api/diag/trace) ---

export interface TraceRuleMatch {
  source: "route_domains" | "route_cidr" | "exclude_cidr" | "reject_cidr" | "list";
  entry: string;
  match?: "exact" | "suffix";
  list_url?: string;
  list_kind?: "domain" | "cidr";
  effective: boolean;
}

export interface TraceSets {
  route: boolean;
  exclude: boolean;
  reject: boolean;
  err?: string;
}

export interface TraceFlow {
  proto: string;
  state?: string;
  src: string;
  sport: number;
  dport: number;
  reply_src?: string;
  mark?: string;
  redirected: boolean;
}

export type TraceVerdict =
  | "proxy"
  | "direct"
  | "bypass"
  | "reject"
  | "capture_missing"
  | "no_capture"
  | "unknown";

export interface TraceIPReport {
  ip: string;
  sets?: TraceSets;
  matches?: TraceRuleMatch[];
  conntrack?: TraceFlow[];
  conntrack_total: number;
  verdict: TraceVerdict;
  verdict_source: "live" | "static";
}

export interface TraceReport {
  target: string;
  kind: "domain" | "ip";
  mode: string;
  capture_installed?: boolean;
  resolve_error?: string;
  domain_matches?: TraceRuleMatch[];
  ips: TraceIPReport[];
  conntrack_error?: string;
  outbound?: { selector: string; now?: string; error?: string };
}

// --- full backup (/api/backup/*) ---

export interface FullBackupResult {
  meta: { format: number; ui_version?: string; created_at: string };
  restored: string[];
  skipped?: string[];
  ui_restart_needed: boolean;
  singbox_restarted: boolean;
  ui_restarting: boolean;
}
