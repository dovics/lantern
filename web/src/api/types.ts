export type DeviceType =
  | 'router'
  | 'computer'
  | 'phone'
  | 'iot'
  | 'printer'
  | 'nas'
  | 'unknown'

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
  uptime_seconds?: number
  current_uptime_seconds?: number
  type_source?: string
}

export interface NotificationItem {
  id: number
  kind: string
  title: string
  body: string
  device_id?: number
  read_at?: number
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
  device_id?: number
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
}

export interface PortMappingsResponse {
  mappings: PortMapping[]
  count: number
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
  started_at?: string
  finished_at?: string
  last_scan_at?: string
  last_duration_ms?: number
  last_found: number
  last_new: number
  last_error?: string
  next_probe_at?: string
  probe_interval_sec: number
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

export interface DeviceEvent {
  id: number
  device_id: number
  kind: string
  detail: string
  meta?: string
  occurred_at: number
}

export interface LanternEvent {
  type: 'notification' | 'device' | 'scan' | 'public_ip' | 'heartbeat' | string
  payload?: unknown
  at: number
}
