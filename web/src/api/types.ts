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
  id: number
  device_id?: number | null
  name: string
  protocol: 'TCP' | 'UDP'
  external_port: number
  internal_port: number
  internal_ip: string
  enabled: boolean
  lease_duration: number
  source: string
  created_at: number
  updated_at: number
  /** false for mappings created outside LANtern (Tailscale / ZeroTier / other apps). */
  owned?: boolean
  /** optional router-side remaining seconds when the backend knows it. */
  lease_remaining?: number
  [key: string]: unknown
}

export interface RouterStatus {
  available: boolean
  capacity?: number
  used?: number
  control_url?: string
  last_sync_at?: string
  last_error?: string
}

export interface PortMappingsResponse {
  mappings: PortMapping[]
  count: number
  router?: RouterStatus
  /** present on degraded/placeholder backends that only know the DB table */
  degraded?: boolean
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
}

export interface NetworkStatus {
  public_ip?: string
  public_ip_since?: number
  online?: boolean
  checked_at?: string
}

export interface UpnpSystemStatus {
  available?: boolean
  control_url?: string
  capacity_estimate?: number
  used?: number
  last_sync_at?: string
  last_error?: string
  public_ip?: string
  public_ip_since?: number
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
  type: 'notification' | 'device' | 'scan' | 'public_ip' | 'heartbeat' | 'hello' | string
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

/** SSE notification event payload: either a notification or a read marker. */
export type NotificationEventPayload =
  | NotificationItem
  | { read_id: number }
  | { read_all: number }
  | { read_all?: number; read_id?: number }
