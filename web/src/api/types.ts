export type DeviceType =
  | 'router'
  | 'computer'
  | 'phone'
  | 'iot'
  | 'printer'
  | 'nas'
  | 'unknown'

export const DEVICE_TYPES: DeviceType[] = ['router', 'computer', 'phone', 'iot', 'printer', 'nas', 'unknown']

export interface Device {
  id: number
  mac: string
  ip: string
  hostname: string
  name: string
  note: string
  vendor: string
  type: DeviceType
  online: boolean
  is_gateway: boolean
  services: string[]
  first_seen: number
  last_seen: number
  // Phase 1 statistics (present on real backend responses).
  online_since?: number
  disconnects?: number
  /** cumulative online seconds, including the current session */
  uptime_seconds?: number
  /** seconds in the current online session; 0 when offline */
  current_uptime_seconds?: number
  type_source?: string
  // --- optional device-classification fields (added by the classify backend;
  // older backends omit them, so all consumers must tolerate undefined) ---
  /** Human-readable (Chinese) reason for the inferred type, e.g. "厂商 Apple + 62078/iPhone 同步端口". */
  type_reason?: string
  /** Coarse 0..1 confidence for the inferred type (1 when manually pinned). */
  type_confidence?: number
  /** Open TCP ports observed during a scan. */
  open_ports?: number[]
  /** Device model from SSDP/UPnP description, when available. */
  model?: string
  /**
   * Network the device was discovered on: "lan" (default, MAC-keyed) or
   * "tailnet" (Tailscale peer, keyed by tailnet_id; mac is "" and ip is 100.x).
   * Older backends omit this field — treat undefined as "lan".
   */
  network?: 'lan' | 'tailnet'
  /** Stable Tailscale node id (Peer.ID) for tailnet devices. */
  tailnet_id?: string
  /** MagicDNS name without the trailing dot, e.g. dev-tm1604.example-tailnet.ts.net. */
  tailnet_dns_name?: string
  /** Operating system: linux / windows / macOS / iOS / android (Tailscale OS or LAN guess). */
  os?: string
  /** True when the tailnet node is currently used as an exit node. */
  exit_node?: boolean
  /** Tailscale ACL tags, e.g. ["tag:server"]. */
  tags?: string[]
  /** Legacy alias kept for older frontend drafts; prefer tailnet_id. */
  tailnet_node_id?: string
  // --- Phase 5: LAN ↔ Tailscale device links (optional; older backends omit) ---
  /** Raw Tailscale CurAddr of a tailnet node, e.g. "192.168.1.49:41641". */
  cur_addr?: string
  /** Present only while this device is linked to its counterpart on the other network. */
  link?: DeviceLink
  /** True for a tailnet device whose automatic link was manually unlinked (auto-link blocked). */
  link_blocked?: boolean
  // --- Phase 6: duplicate LAN devices (random MAC) auto-merge (optional; older backends omit) ---
  /** Secondary LAN device: id of the primary device this record is merged into. */
  merged_into?: number
  /**
   * Primary LAN device: summaries of every secondary device merged into it.
   * Summaries intentionally omit `link` / `merged_devices` (no recursion).
   */
  merged_devices?: DeviceSummary[]
  /** True when this device is involved in a user manual split (auto-merge blocked). */
  merge_blocked?: boolean
  /** Aggregated online state: true when any device in the merge group is online. */
  group_online?: boolean
  /** Tolerated optional merge metadata (older/alternate backends may put it on the record). */
  merge_source?: string
  merge_confidence?: string
  merge_reason?: string
  // --- 本机节点 (optional; older backends omit) ---
  /**
   * True for the two records representing the LANtern host itself (one LAN
   * row + one tailnet row, linked with source "self"). Self devices are never
   * deletable, do not support Wake-on-LAN and do not participate in manual
   * link / duplicate-merge overrides.
   */
  is_self?: boolean
  // --- 服务目录检测增强 (optional; older backends omit) ---
  /** Unix seconds of the last service port scan (quick or full). */
  ports_scanned_at?: number
  /** mDNS SRV service instances observed on this device. */
  mdns_services?: MdnsServiceInstance[]
  /** HTTP header-probe fingerprint captured during scans (used by the catalog). */
  http_title?: string
  http_server?: string
  http_port?: number
}

/** One mDNS SRV service instance advertised by a device. */
export interface MdnsServiceInstance {
  /** Service type, e.g. "_http._tcp" or "_companion-link._tcp". */
  service: string
  port?: number
  /** Instance / display name (e.g. "Living Room TV"). */
  name?: string
}

/** Compact summary of a merged LAN member embedded in `primary.merged_devices`. */
export interface DeviceSummary {
  id: number
  network?: 'lan' | 'tailnet' | string
  ip: string
  mac?: string
  hostname: string
  name: string
  online: boolean
  os?: string
  type: DeviceType
  vendor?: string
  model?: string
  services?: string[]
  merge_source?: string
  merge_confidence?: string
  merge_reason?: string
  has_tailnet_link?: boolean
  is_self?: boolean
  /** Compact summary of the tailnet node linked to this member (when has_tailnet_link). */
  linked_tailnet_device?: DeviceLinkPeer
}

/** Row of GET /api/device-merges. */
export interface DeviceMerge {
  id?: number
  primary_device_id: number
  merged_device_id: number
  source: string
  confidence: string
  reason: string
  manual_blocked?: boolean
  created_at?: number
  updated_at?: number
}

export interface DeviceMergesResponse {
  merges: DeviceMerge[]
  count: number
}

export type DeviceMergeAction = 'link' | 'unlink' | 'auto'

export interface DeviceMergeUpdateInput {
  primary_device_id?: number
  merged_device_id?: number
  action: DeviceMergeAction
}

export interface DeviceMergeUpdateResponse {
  ok?: boolean
  action?: string
  /** Tolerate either singular naming for the affected merge row. */
  merge?: DeviceMerge | null
  merged?: DeviceMerge | null
  manual_blocked?: boolean
  block?: DeviceMerge
  merges?: DeviceMerge[]
  count?: number
  error?: string
}

export type DeviceLinkSource = 'auto_cur_addr' | 'auto_hostname' | 'auto_similar' | 'manual' | 'self'
export type DeviceLinkConfidence = 'strong' | 'weak'

/** Compact summary of the linked counterpart embedded in `Device.link`. */
export interface DeviceLinkPeer {
  id: number
  network?: 'lan' | 'tailnet' | string
  ip: string
  mac?: string
  hostname: string
  name: string
  online: boolean
  os?: string
  type: DeviceType
  is_self?: boolean
}

/** Embedded link info on a linked `Device` (both sides carry the other's summary). */
export interface DeviceLink {
  id: number
  source: DeviceLinkSource | string
  confidence: DeviceLinkConfidence | string
  reason: string
  linked_device_id: number
  linked_device: DeviceLinkPeer
}

/** Row of GET /api/device-links. */
export interface DeviceLinkRecord {
  id?: number
  lan_device_id: number
  tailnet_device_id: number
  source: DeviceLinkSource | string
  confidence: DeviceLinkConfidence | string
  reason: string
  manual_blocked?: boolean
  created_at?: number
  updated_at?: number
}

export interface DeviceLinksResponse {
  links: DeviceLinkRecord[]
  count: number
}

export type DeviceLinkAction = 'link' | 'unlink' | 'auto'

export interface DeviceLinkUpdateInput {
  /** Required for link/unlink; optional (single-id auto) for auto. */
  lan_device_id?: number
  tailnet_device_id?: number
  action: DeviceLinkAction
}

export interface DeviceLinkUpdateResponse {
  ok?: boolean
  action?: string
  link?: DeviceLinkRecord | null
  /** unlink: true when auto re-linking is blocked for the pair. */
  manual_blocked?: boolean
  /** unlink: the manual_blocked row written for the pair. */
  block?: DeviceLinkRecord
  links?: DeviceLinkRecord[]
  count?: number
  error?: string
}

/** `capabilities.tailscale` from /api/health and /api/system (optional enhancement). */
export interface TailscaleCapability {
  available: boolean
  reason?: string
  /** Tailnet peer count (excludes the local node itself). */
  node_count?: number
  /** MagicDNS suffix / tailnet name when known, e.g. example-tailnet.ts.net. */
  tailnet?: string
}

/** `/api/system` tailscale summary — only present when the monitor is running. */
export interface TailscaleSystemStatus {
  available: boolean
  reason?: string
  backend_state?: string
  self_ip?: string
  self_hostname?: string
  self_dns_name?: string
  tailnet?: string
  tailnet_name?: string
  magic_dns_suffix?: string
  peer_count?: number
  online_count?: number
  last_sync_at?: number
  error?: string
  refresh_interval_sec?: number
}

export interface NotificationItem {
  id: number
  kind: string
  title: string
  body: string
  device_id?: number | null
  read_at?: number | null
  created_at: number
}

export interface NotificationsResponse {
  notifications: NotificationItem[]
  unread: number
}

export interface DevicesResponse {
  devices: Device[]
  count: number
}

export interface PortMapping {
  /**
   * Mapping id: >0 = LANtern ledger id (owned); <0 = deterministic synthesized
   * id for a non-owned router entry (decodes to protocol + external_port).
   * Pass it straight to DELETE /api/port-mappings/{id}.
   */
  id: number
  device_id?: number | null
  /** Display name: owned = ledger name without the "lantern: " prefix; non-owned = raw router description. */
  name: string
  /** Full router description, e.g. "lantern: nas-web" for owned mappings. */
  description?: string
  protocol: 'TCP' | 'UDP'
  external_port: number
  internal_port: number
  internal_ip: string
  enabled: boolean
  /** 0 = permanent; max 604800 (7 days). */
  lease_duration: number
  /** "lantern" (owned by LANtern) | "upnp" (discovered on router, not owned). */
  source: string
  created_at: number
  updated_at: number
  /** Whether LANtern owns this mapping (the authoritative flag for UI). */
  owned?: boolean
  /** Seconds left for leased owned mappings. */
  lease_remaining?: number | null
  /** Compatibility for older payloads. */
  owner?: string
  /** Whether the mapping is currently present on the router. */
  present?: boolean
  /**
   * Whether internal_ip belongs to the LANtern host itself. Many routers
   * (e.g. Huawei ONTs) only allow the device a mapping points at to delete it;
   * non-deletable entries may be rejected with 409 code=delete_rejected.
   */
  deletable?: boolean
}

/** Error body shape for 409 responses on port-mapping delete/create. */
export interface PortMappingErrorBody {
  error?: string
  code?: string
  /** Raw UPnP error code (e.g. 714 = NoSuchEntryInArray) from the router. */
  upnp_code?: number
  /** The existing mapping involved in a conflict / rejected delete. */
  existing?: PortMapping
  detail?: string
  /** 409 target_not_allowed: IPs the router accepts as internal target (e.g. this host only). */
  allowed_ips?: string[]
}

export interface RouterStatus {
  available: boolean
  capacity?: number
  used?: number
  control_url?: string
  /** IGD friendlyName, e.g. "Huawei IGD". */
  name?: string
  udn?: string
  /** Unix seconds (the backend returns a number; string accepted for compatibility). */
  last_sync_at?: number | string
  last_error?: string
  /** True when the mapping table is full / writes fail: read-only + keep-alive only. */
  degraded?: boolean
  degraded_reason?: string
  /** Primary local IPv4 of the LANtern host (e.g. "192.168.1.59"); optional on older backends. */
  local_ip?: string
  /** All local IPv4 addresses of the LANtern host. */
  local_ips?: string[]
  /** True when this router only accepts mappings targeting the LANtern host itself. */
  only_local_targets?: boolean
}

export interface PortMappingsResponse {
  mappings: PortMapping[]
  count: number
  router?: RouterStatus
}

export interface PortMappingCreateInput {
  device_id?: number
  name?: string
  protocol: 'TCP' | 'UDP'
  external_port: number
  internal_port: number
  internal_ip: string
  lease_duration?: number
  overwrite?: boolean
}

export interface Capability {
  available: boolean
  reason?: string
}

export interface Capabilities {
  arp: Capability
  icmp: Capability
  neighbor: Capability
  mdns: Capability
  ssdp: Capability
  tcp_probe: Capability
  upnp: Capability
  /** Optional (older backends omit it): Tailscale tailnet discovery status. */
  tailscale?: TailscaleCapability
  raw_sockets: boolean
  degraded: boolean
  reasons?: string[]
}

export interface InterfaceSummary {
  name: string
  ip: string
  subnet: string
  broadcast: string
  gateway: string
  mac: string
}

export interface ScanStatus {
  running: boolean
  scan_id?: number
  phase?: string
  trigger?: string
  started_at?: string | null
  finished_at?: string | null
  last_scan_at?: string | null
  last_duration_ms?: number
  last_found: number
  last_new: number
  last_error?: string
  next_probe_at?: string | null
  probe_interval_sec: number
  /** Periodic full scan interval in seconds (0 = disabled). */
  scan_interval_sec?: number
  /** Next scheduled periodic scan time. */
  next_scan_at?: string | null
  /** Adaptive fast probe interval for recently offline devices (0 = disabled). */
  fast_probe_interval_sec?: number
  /** How long a just-offline device stays eligible for fast probing. */
  recent_offline_window_sec?: number
  /** True when fast probing is enabled. */
  fast_probe_enabled?: boolean
}

export interface NetworkStatus {
  public_ip?: string
  public_ip_since?: number
  online?: boolean
  checked_at?: string
}

export interface UpnpSystemStatus {
  available?: boolean
  reason?: string
  control_url?: string
  capacity_estimate?: number
  used?: number
  /** Unix seconds (or RFC3339 string from older builds). */
  last_sync_at?: number | string
  last_error?: string
  public_ip?: string
  public_ip_since?: number
  public_ip_checked_at?: number
  public_ip_ok?: boolean
  public_ip_error?: string
  owned_count?: number
  degraded?: boolean
  degraded_reason?: string
  reconcile_interval_sec?: number
  public_ip_interval_sec?: number
  last_rebuild_count?: number
  last_rebuild_at?: number
}

export interface HealthResponse {
  status: string
  service: string
  db: string
  uptime_sec: number
  subscribers: number
  time: number
  degraded?: boolean
  capabilities?: Capabilities
  port?: string
  interface?: InterfaceSummary
  scan?: ScanStatus
  version?: string
}

export interface SystemResponse {
  service: string
  version?: string
  uptime_sec: number
  time: number
  addr?: string
  degraded: boolean
  capabilities: Capabilities
  interface?: InterfaceSummary
  scan?: ScanStatus
  network?: NetworkStatus
  upnp?: UpnpSystemStatus
  /** Present only when the monitor is running (older/placeholder backends omit it). */
  tailscale?: TailscaleSystemStatus
  /** Optional Phase 2 metrics summary (older backends omit it). */
  metrics?: MetricsSystemStatus
  /** Optional Phase 3 security/webhook summary (older backends omit it). */
  security?: SystemSecuritySummary
  device_count: number
  online_count: number
  subscribers: number
  public_ip?: string
}

export interface DeviceEvent {
  id: number
  device_id: number
  kind: string
  detail: string
  meta?: string
  occurred_at: number
}

export interface DeviceEventsResponse {
  events: DeviceEvent[]
  count: number
  total: number
  next_before?: number
}

export interface DeviceIPEntry {
  ip: string
  first_seen: number
  last_seen: number
}

export interface DeviceIPsResponse {
  ips: DeviceIPEntry[]
  count: number
}

export interface ScanTriggerResponse {
  accepted: boolean
  scan_id?: number
  status?: ScanStatus
}

export interface WolResult {
  ok: boolean
  mac?: string
  broadcast?: string[]
  targets?: string[]
  error?: string
}

export interface LanternEvent {
  type:
    | 'notification'
    | 'device'
    | 'device_link'
    | 'scan'
    | 'service_scan'
    | 'public_ip'
    | 'upnp'
    | 'heartbeat'
    | 'hello'
    | string
  payload?: unknown
  at: number
}

/** Payload of the SSE `device` event (delete uses {deleted_id}). */
export interface DeviceEventPayload {
  id?: number
  online?: boolean
  device?: Device
  reason?: string
  deleted_id?: number
}

/** Payload of the SSE `scan` event. */
export interface ScanEventPayload {
  scan_id?: number
  running?: boolean
  phase?: string
  trigger?: string
  found?: number
  new?: number
  duration_ms?: number
}

/** Payload of the SSE `public_ip` event. */
export interface PublicIpEventPayload {
  ip?: string
  prev_ip?: string
  changed_at?: number
}

/** Payload of the SSE `upnp` event (created/updated/overwritten/deleted/rebuilt). */
export interface UpnpEventPayload {
  action?: 'created' | 'updated' | 'overwritten' | 'deleted' | 'rebuilt' | string
  /** Present for created/updated/overwritten. */
  mapping?: PortMapping
  /** Present for deleted. */
  protocol?: string
  external_port?: number
  owned?: boolean
  force?: boolean
  /** Present for rebuilt. */
  count?: number
  mappings?: PortMapping[]
  reason?: string
}

/** SSE notification event payload: either a notification or a read marker. */
export type NotificationEventPayload =
  | NotificationItem
  | { read_id: number }
  | { read_all: number }
  | { read_all?: number; read_id?: number }

// ============================================================================
// Phase 2: service catalog, network health, DNS, speed, IPv6 observation.
// All of these are optional backend features — every consumer must tolerate
// 404/503 and missing fields gracefully.
// ============================================================================

export type ServiceKind =
  | 'web'
  | 'nas'
  | 'smb'
  | 'printer'
  | 'ssh'
  | 'rdp'
  | 'vnc'
  | 'router'
  | 'media'
  | 'camera'
  | 'iot'
  | 'apple'
  | 'airplay'
  | 'other'
  | 'plex'
  | 'jellyfin'
  | 'ollama'
  | 'home-assistant'

export interface ServiceEntry {
  id: string
  device_id: number
  device_name: string
  ip: string
  network?: 'lan' | 'tailnet' | string
  kind: ServiceKind | string
  label: string
  /**
   * May be null / empty (e.g. non-web services). Non-http(s) schemes such as
   * ssh://, rdp://, tcp://, smb://, ipp:// are not openable in a browser —
   * only http:// and https:// enable the "打开" button.
   */
  url?: string | null
  ports?: number[]
  protocol?: string
  /** port | service | device | mdns | mdns-srv | ssdp | http | type ... */
  source?: string
  confidence?: number
  reason?: string
  /** Unix seconds when the device's port scan producing this entry finished. */
  scanned_at?: number
}

export interface ServicesResponse {
  services: ServiceEntry[]
  count: number
  by_kind?: Record<string, number>
  devices_scanned?: number
  updated_at?: number
}

export type ServiceScanMode = 'quick' | 'full'
export type ServiceScanScope = 'lan' | 'tailnet' | 'all'

/** POST /api/services/rescan request body (all fields optional). */
export interface ServiceRescanInput {
  /** Target one device; required for mode "full" (LAN devices only). */
  device_id?: number
  scope?: ServiceScanScope | string
  mode?: ServiceScanMode
  /** Extra comma-separated ports/ranges, e.g. "3000,8080,9000-9010". */
  ports?: string
}

/** POST /api/services/rescan 202 response. */
export interface ServiceRescanResponse {
  scan_id?: number
  running?: boolean
  device_ids?: number[]
  mode?: ServiceScanMode | string
  total_ports?: number
  scope?: ServiceScanScope | string
  error?: string
}

/**
 * SSE `service_scan` event payload. Sent during a rescan to report progress
 * and once at the end with `running:false, phase:"done"`.
 */
export interface ServiceScanEvent {
  scan_id?: number
  running?: boolean
  device_id?: number
  phase?: 'port_scan' | 'enrich' | 'done' | string
  done_ports?: number
  total_ports?: number
  open_ports?: number[]
  error?: string
  started_at?: number
  finished_at?: number
  /** Present in the final done event: per-device scan results. */
  results?: ServiceScanResult[]
}

/** One device's outcome in the final `service_scan` done event. */
export interface ServiceScanResult {
  device_id?: number
  ip?: string
  open_ports?: number[]
  ports_scanned_at?: number
  error?: string
}

export interface HealthTargetInfo {
  device_id: number
  name: string
  ip: string
  is_gateway: boolean
  enabled: boolean
  type?: string
  network?: string
}

export interface HealthTargetsResponse {
  targets: HealthTargetInfo[]
  max_targets?: number
  interval_sec?: number
  updated_at?: number
}

export type HealthStatus = 'ok' | 'warn' | 'down' | 'unknown'

export interface HealthSummaryTarget {
  device_id: number
  name: string
  ip: string
  is_gateway: boolean
  last_ts?: number
  last_rtt_ms?: number | null
  last_loss_pct?: number | null
  avg_ms?: number | null
  p95_ms?: number | null
  loss_pct?: number | null
  status?: HealthStatus | string
}

export interface HealthSummaryResponse {
  range?: string
  targets: HealthSummaryTarget[]
  updated_at?: number
}

export interface HealthSeriesPoint {
  ts: number
  rtt_avg_ms?: number | null
  rtt_min_ms?: number | null
  rtt_max_ms?: number | null
  jitter_ms?: number | null
  loss_pct?: number | null
  source?: 'icmp' | 'tcp' | string
}

export interface HealthSeriesSummary {
  /** RTT fields are null when there is no valid RTT sample in the range. */
  avg_ms?: number | null
  min_ms?: number | null
  max_ms?: number | null
  p95_ms?: number | null
  loss_pct?: number | null
  samples?: number
  last_ts?: number
}

export interface HealthSeriesResponse {
  target_ip?: string
  device_id?: number
  range?: string
  from?: number
  to?: number
  interval_sec?: number
  points: HealthSeriesPoint[]
  summary?: HealthSeriesSummary
}

export interface HealthCheckResponse {
  accepted?: boolean
  running?: boolean
  error?: string
}

export interface DnsPoint {
  ts: number
  ok: boolean
  duration_ms?: number | null
}

export interface DnsDomainSummary {
  ok_pct?: number | null
  avg_ms?: number | null
  p95_ms?: number | null
  failures?: number
  last_ok?: boolean | null
  last_error?: string
}

export interface DnsDomainSeries {
  domain: string
  points: DnsPoint[]
  summary?: DnsDomainSummary
}

export interface DnsMetricsResponse {
  range?: string
  from?: number
  to?: number
  resolver?: string
  interval_sec?: number
  last_run_at?: number
  series: DnsDomainSeries[]
}

export interface DnsTestResult {
  domain: string
  ok: boolean
  duration_ms?: number
  ips?: string[]
  error?: string
}

export interface DnsTestResponse {
  resolver?: string
  results: DnsTestResult[]
  ran_at?: number
}

export interface SpeedPoint {
  ts: number
  mbps?: number | null
  ttfb_ms?: number | null
  duration_ms?: number | null
  bytes?: number | null
  ok: boolean
  error?: string
  /** Upload probe result. Three states: absent/null = not measured, up_ok=false + up_error = failed, up_ok=true = success. */
  up_mbps?: number | null
  up_bytes?: number | null
  up_duration_ms?: number | null
  up_ttfb_ms?: number | null
  up_ok?: boolean | null
  up_error?: string
}

export interface SpeedSummary {
  avg_mbps?: number | null
  max_mbps?: number | null
  min_mbps?: number | null
  samples?: number
  /** Upload summary: only successful upload samples are counted. */
  up_avg_mbps?: number | null
  up_max_mbps?: number | null
  up_min_mbps?: number | null
  up_samples?: number
}

export interface SpeedMetricsResponse {
  range?: string
  from?: number
  to?: number
  url?: string
  /** Current upload probe endpoint (empty/omitted when not configured). */
  upload_url?: string
  upload_bytes?: number
  upload_timeout_ms?: number
  interval_sec?: number
  running?: boolean
  last_run_at?: number
  last_error?: string
  latest?: SpeedPoint | null
  series: SpeedPoint[]
  summary?: SpeedSummary
}

export interface SpeedTestStartResponse {
  accepted?: boolean
  running?: boolean
  error?: string
  code?: string
}

export type SpeedTestMode = 'both' | 'down'

export interface Ipv6Address {
  iface: string
  addr: string
  scope?: string
}

export interface Ipv6Listener {
  proto: string
  /** "[::]" for wildcard, or "[addr]" for a specific address. */
  bind?: string
  port: number
  wildcard?: boolean
}

export interface Ipv6HostInfo {
  global_available?: boolean
  addresses?: Ipv6Address[]
  global_ips?: string[]
  listening?: Ipv6Listener[]
  listening_wildcard_count?: number
}

export interface Ipv6DeviceInfo {
  device_id: number
  name?: string
  ip?: string
  mac?: string
  link_local?: string[]
  global?: string[]
  ula?: string[]
}

export interface Ipv6Neighbor {
  mac?: string
  addr: string
}

/** Optional `/api/system.security` summary (Phase 3; present when security/webhook wired). */
export interface SystemSecuritySummary {
  risk?: string
  events_24h?: number
  unacked_high?: number
  gateway_mac_matches?: boolean
  exposure_risk?: string
  exposure_score?: number
  webhooks_enabled?: number
}

/** Optional `/api/system.metrics` summary (present when metrics.Service is wired). */
export interface MetricsSystemStatus {
  health_targets?: number
  health_interval_sec?: number
  dns_interval_sec?: number
  dns_resolver?: string
  speed_interval_sec?: number
  speed_running?: boolean
  ipv6_interval_sec?: number
  ipv6_available?: boolean
  ipv6_exposed_risk?: string
}

export type Ipv6Risk = 'none' | 'low' | 'medium' | 'high'

export interface Ipv6Summary {
  devices_with_global?: number
  devices_with_link_local?: number
  wildcard_v6_listeners?: number
  exposed_risk?: Ipv6Risk | string
}

export interface Ipv6MetricsResponse {
  available?: boolean
  reason?: string
  checked_at?: number
  interval_sec?: number
  host?: Ipv6HostInfo
  devices?: Ipv6DeviceInfo[]
  neighbors_without_device?: Ipv6Neighbor[]
  summary?: Ipv6Summary
  notes?: string[]
  recommendations?: string[]
}

/** SSE `metrics` event payload. */
export interface MetricsEventPayload {
  kind?: 'health' | 'dns' | 'speed' | 'ipv6' | string
  at?: number
}

// ============================================================================
// Phase 3: security center (ARP watch + public exposure self-check) & webhooks.
// Optional backend features — tolerate 404/503 and missing/null fields.
// ============================================================================

export type SecurityRisk = 'none' | 'low' | 'medium' | 'high'
export type SecuritySeverity = 'info' | 'low' | 'medium' | 'high'

export interface SecurityGateway {
  ip?: string
  mac?: string
  baseline_mac?: string
  mac_matches?: boolean
  baseline_at?: number
}

export interface SecurityStatusResponse {
  ok?: boolean
  risk?: SecurityRisk | string
  gateway?: SecurityGateway | null
  last_check_at?: number
  events_24h?: number
  unacked_high?: number
  counts_by_kind?: Record<string, number>
  /** Optional exposure summary embedded in status. */
  exposure?: { risk?: string; score?: number; checked_at?: number; exposed_mappings?: number } | null
}

export interface SecurityEvent {
  id: number
  ts: number
  kind?: string
  severity?: SecuritySeverity | string
  ip?: string
  mac?: string
  detail?: string
  meta?: Record<string, unknown> | null
  acked_at?: number | null
}

export interface SecurityEventsResponse {
  events: SecurityEvent[]
  count: number
  from?: number
  to?: number
  by_kind?: Record<string, number>
  by_severity?: Record<string, number>
}

export interface ExposureMapping {
  protocol: string
  external_port: number
  internal_ip?: string
  internal_port?: number
  description?: string
  owned?: boolean
  listening?: boolean
  deletable?: boolean
  tool_owned?: boolean
  risk?: SecurityRisk | string
  notes?: string[]
  recommendation?: string
}

export interface ExposureLocalListener {
  proto?: string
  bind?: string
  port: number
  sensitive?: boolean
  service?: string
  note?: string
}

export interface ExposureVmSummary {
  upnp_entries?: number
  exposed_entries?: number
  high_risk?: number
  medium_risk?: number
  tool_owned?: number
}

export interface ExposureSummary {
  risk?: SecurityRisk | string
  score?: number
  exposed_mappings?: number
  high_risk?: number
  medium_risk?: number
  sensitive_local_ports?: number[]
  recommendations?: string[]
}

export interface ExposureReport {
  available?: boolean
  reason?: string
  checked_at?: number
  public_ip?: string
  upnp_available?: boolean
  vm?: ExposureVmSummary
  mappings?: ExposureMapping[]
  local_listeners?: ExposureLocalListener[]
  summary?: ExposureSummary
  notes?: string[]
}

export interface Webhook {
  id: number
  name: string
  url: string
  events: string[]
  enabled: boolean
  has_secret?: boolean
  last_status?: number | null
  last_error?: string
  last_delivery_at?: number | null
  fail_count?: number
  created_at?: number
  updated_at?: number
}

export interface WebhooksResponse {
  webhooks: Webhook[]
  count: number
  available?: boolean
  reason?: string
}

export interface WebhookEventOption {
  event: string
  description?: string
  category?: string
}

export interface WebhookEventsResponse {
  events: WebhookEventOption[]
}

export interface WebhookInput {
  name: string
  url: string
  /** Omit on update to keep the existing secret; "" clears it. */
  secret?: string
  events: string[]
  enabled: boolean
}

export interface WebhookDelivery {
  id: number
  webhook_id?: number
  delivery_id?: string
  event?: string
  attempt?: number
  status?: number
  ok?: boolean
  duration_ms?: number
  error?: string
  created_at?: number
}

export interface WebhookDeliveriesResponse {
  deliveries: WebhookDelivery[]
  count: number
}

export interface WebhookTestResult {
  ok: boolean
  status?: number | null
  duration_ms?: number
  error?: string
}

/**
 * SSE `security` event payload:
 * - ARP events: {id, kind, severity, ip, mac, title, detail, meta, ts, at}
 * - exposure_risk_changed: {kind:"exposure_risk_changed", severity, title, detail,
 *   prev_risk, risk, score, at, ts}
 */
export interface SecurityEventPayload {
  id?: number
  kind?: string
  severity?: string
  risk?: string
  prev_risk?: string
  score?: number
  title?: string
  ip?: string
  mac?: string
  detail?: string
  meta?: Record<string, unknown>
  event?: SecurityEvent
  ts?: number
  at?: number
}

/** SSE `webhook` event payload. */
export interface WebhookEventPayload {
  id?: number
  event?: string
  ok?: boolean
  status?: number
  at?: number
}

// --- Phase 4: custom topology boards ---

export interface TopologyBoard {
  id: number
  name: string
  /** device id (string) -> node top-left position (flow coords) */
  positions: Record<string, { x: number; y: number }>
  /** hidden device ids (decimal strings, ascending) — Phase 4.1 */
  hidden?: string[]
  hidden_count?: number
  /** Internal: false when an older backend's board JSON had no hidden field. */
  hidden_supported?: boolean
  device_count?: number
  created_at?: number
  updated_at?: number
}

export interface TopologyBoardsResponse {
  boards: TopologyBoard[]
  count: number
}

export interface BoardInput {
  name?: string
  positions?: Record<string, { x: number; y: number }>
  hidden?: string[]
}

/** SSE `layout` event payload (board created/updated/deleted). */
export interface BoardEventPayload {
  board_id?: number
  action?: 'created' | 'updated' | 'deleted' | string
}
