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

export interface HealthResponse {
  status: string
  service: string
  db: string
  uptime_sec: number
  subscribers: number
  time: number
}

export interface DeviceEvent {
  id: number
  device_id: number
  kind: string
  detail: string
  occurred_at: number
}

export interface LanternEvent {
  type: 'notification' | 'device' | 'public_ip' | 'heartbeat' | string
  payload?: unknown
  at: number
}
