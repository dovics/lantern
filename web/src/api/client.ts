import type {
  Device,
  DeviceEvent,
  DevicesResponse,
  HealthResponse,
  NotificationItem,
  NotificationsResponse,
  PortMapping,
  PortMappingsResponse,
} from './types'
import { MOCK_DEVICES } from '../lib/mock'

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    headers: { Accept: 'application/json', ...(init?.body ? { 'Content-Type': 'application/json' } : {}) },
    ...init,
  })
  if (!res.ok) {
    let detail = `${res.status} ${res.statusText}`
    try {
      const body = (await res.json()) as { error?: string }
      if (body.error) detail = body.error
    } catch {
      /* ignore non-JSON error bodies */
    }
    throw new Error(detail)
  }
  if (res.status === 204) return undefined as T
  return (await res.json()) as T
}

export interface DevicesResult {
  devices: Device[]
  /** true when the data came from the built-in demo fallback */
  demo: boolean
  /** true when the backend returned an empty list (no demo data injected) */
  empty: boolean
}

/** GET /api/devices — with a built-in demo fallback if the backend is down. */
export async function fetchDevices(): Promise<DevicesResult> {
  try {
    const data = await request<DevicesResponse>('/api/devices')
    if (data.devices.length === 0) {
      return { devices: MOCK_DEVICES, demo: true, empty: true }
    }
    return { devices: data.devices, demo: false, empty: false }
  } catch {
    return { devices: MOCK_DEVICES, demo: true, empty: false }
  }
}

export async function fetchNotifications(): Promise<NotificationsResponse> {
  return request<NotificationsResponse>('/api/notifications')
}

export async function markNotificationRead(id: number): Promise<void> {
  await request(`/api/notifications/${id}/read`, { method: 'POST' })
}

export async function markAllNotificationsRead(): Promise<void> {
  await request('/api/notifications/read-all', { method: 'POST' })
}

export async function fetchHealth(): Promise<HealthResponse> {
  return request<HealthResponse>('/api/health')
}

export async function fetchPortMappings(): Promise<PortMappingsResponse> {
  return request<PortMappingsResponse>('/api/port-mappings')
}

export async function createPortMapping(input: {
  device_id?: number
  name: string
  protocol: 'TCP' | 'UDP'
  external_port: number
  internal_port: number
  internal_ip: string
  lease_duration?: number
}): Promise<PortMapping> {
  return request<PortMapping>('/api/port-mappings', {
    method: 'POST',
    body: JSON.stringify(input),
  })
}

export async function deletePortMapping(id: number): Promise<void> {
  await request(`/api/port-mappings/${id}`, { method: 'DELETE' })
}

export async function updateDevice(
  id: number,
  patch: { name?: string; note?: string },
): Promise<Device> {
  // Send only the fields that are present so a name-only edit never clears
  // the note (the backend PATCH is a partial update).
  const body: Record<string, string> = {}
  if (patch.name !== undefined) body.name = patch.name
  if (patch.note !== undefined) body.note = patch.note
  return request<Device>(`/api/devices/${id}`, {
    method: 'PATCH',
    body: JSON.stringify(body),
  })
}

export async function wakeOnLan(
  id: number,
): Promise<{ ok: boolean; mac?: string; broadcast?: string[]; error?: string }> {
  return request(`/api/devices/${id}/wol`, { method: 'POST' })
}

export async function fetchDeviceEvents(id: number, limit = 50): Promise<DeviceEvent[]> {
  const data = await request<{ events: DeviceEvent[]; count: number }>(
    `/api/devices/${id}/events?limit=${limit}`,
  )
  return data.events
}

export interface RefreshScanResult {
  accepted: boolean
  message: string
}

/** Trigger an asynchronous discovery scan (ARP sweep + mDNS/SSDP query). */
export async function refreshScan(): Promise<RefreshScanResult> {
  try {
    const res = await request<{ accepted: boolean; scan_id: number }>('/api/scan', { method: 'POST' })
    return { accepted: res.accepted, message: `扫描已开始（#${res.scan_id}），结果稍后刷新` }
  } catch {
    return { accepted: false, message: '无法触发扫描：后端不可达或当前处于演示模式' }
  }
}

export async function exportDevices(devices: Device[]): Promise<void> {
  const payload = {
    exported_at: new Date().toISOString(),
    count: devices.length,
    devices,
  }
  const blob = new Blob([JSON.stringify(payload, null, 2)], { type: 'application/json' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `lantern-devices-${new Date().toISOString().slice(0, 10)}.json`
  document.body.appendChild(a)
  a.click()
  a.remove()
  URL.revokeObjectURL(url)
}

export type { NotificationItem }
