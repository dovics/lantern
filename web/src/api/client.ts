import type {
  Device,
  DeviceEventsResponse,
  DeviceIPEntry,
  DeviceIPsResponse,
  DeviceType,
  DevicesResponse,
  HealthResponse,
  NotificationItem,
  NotificationsResponse,
  PortMapping,
  PortMappingCreateInput,
  PortMappingsResponse,
  ScanStatus,
  ScanTriggerResponse,
  SystemResponse,
  WolResult,
} from './types'

/** Error thrown for any non-2xx API response, carrying the parsed body. */
export class ApiError extends Error {
  status: number
  body: unknown
  constructor(status: number, message: string, body?: unknown) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.body = body
  }
}

/** Extract a human-readable error message from an arbitrary error response body. */
export function errorMessage(body: unknown, fallback: string): string {
  if (body && typeof body === 'object') {
    const rec = body as Record<string, unknown>
    for (const key of ['error', 'message', 'detail']) {
      if (typeof rec[key] === 'string' && rec[key]) return rec[key] as string
    }
  }
  return fallback
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  let res: Response
  try {
    res = await fetch(path, {
      headers: { Accept: 'application/json', ...(init?.body ? { 'Content-Type': 'application/json' } : {}) },
      ...init,
    })
  } catch {
    throw new ApiError(0, '无法连接后端服务', undefined)
  }
  if (!res.ok) {
    const raw = await res.text().catch(() => '')
    let body: unknown = undefined
    if (raw) {
      try {
        body = JSON.parse(raw)
      } catch {
        body = undefined
      }
    }
    const detail = errorMessage(body, raw && raw.length < 240 ? raw : `${res.status} ${res.statusText}`)
    throw new ApiError(res.status, detail || `${res.status} ${res.statusText}`, body)
  }
  if (res.status === 204) return undefined as T
  const ct = res.headers.get('content-type') ?? ''
  if (!ct.includes('json')) return (await res.text()) as unknown as T
  return (await res.json()) as T
}

// --- devices ---

export async function fetchDevices(): Promise<Device[]> {
  const data = await request<DevicesResponse>('/api/devices')
  return Array.isArray(data.devices) ? data.devices : []
}

export async function updateDevice(
  id: number,
  patch: { name?: string; note?: string; type?: DeviceType },
): Promise<Device> {
  // Send only the fields present so a name-only edit never clears the note.
  const body: Record<string, string> = {}
  if (patch.name !== undefined) body.name = patch.name
  if (patch.note !== undefined) body.note = patch.note
  if (patch.type !== undefined) body.type = patch.type
  return request<Device>(`/api/devices/${id}`, { method: 'PATCH', body: JSON.stringify(body) })
}

export async function fetchDeviceEvents(
  id: number,
  opts: { limit?: number; before?: number; offset?: number } = {},
): Promise<DeviceEventsResponse> {
  const params = new URLSearchParams()
  params.set('limit', String(opts.limit ?? 30))
  if (opts.before) params.set('before', String(opts.before))
  if (opts.offset) params.set('offset', String(opts.offset))
  const data = await request<DeviceEventsResponse>(`/api/devices/${id}/events?${params.toString()}`)
  return {
    events: data.events ?? [],
    count: data.count ?? data.events?.length ?? 0,
    total: data.total ?? data.events?.length ?? 0,
    next_before: data.next_before,
  }
}

export async function fetchDeviceIPs(id: number): Promise<DeviceIPEntry[]> {
  const data = await request<DeviceIPsResponse>(`/api/devices/${id}/ips`)
  return data.ips ?? []
}

export async function wakeOnLan(id: number): Promise<WolResult> {
  return request<WolResult>(`/api/devices/${id}/wol`, { method: 'POST' })
}

export async function wakeOnLanMAC(mac: string): Promise<WolResult> {
  return request<WolResult>('/api/wol', { method: 'POST', body: JSON.stringify({ mac }) })
}

/** Trigger an asynchronous discovery scan. Throws ApiError on failure. */
export async function triggerScan(): Promise<ScanTriggerResponse> {
  return request<ScanTriggerResponse>('/api/scan', { method: 'POST' })
}

/**
 * Download the server-side device export (CSV or JSON) via a browser download.
 * Falls back to a client-side JSON blob when `fallbackDevices` is provided
 * (demo mode where the backend is unreachable).
 */
export async function downloadDevicesExport(
  format: 'csv' | 'json',
  fallbackDevices?: Device[],
): Promise<number> {
  const url = `/api/devices/export?format=${encodeURIComponent(format)}`
  try {
    const res = await fetch(url, { headers: { Accept: 'application/json, text/csv;q=0.9, */*;q=0.5' } })
    if (!res.ok) throw new ApiError(res.status, `${res.status} ${res.statusText}`)
    const blob = await res.blob()
    saveBlob(blob, `lantern-devices.${format}`)
    const text = await blob.text()
    if (format === 'json') {
      try {
        const parsed = JSON.parse(text) as { count?: number }
        return parsed.count ?? fallbackDevices?.length ?? 0
      } catch {
        return fallbackDevices?.length ?? 0
      }
    }
    // CSV: header + one line per device
    return Math.max(0, text.trim().split(/\r?\n/).length - 1)
  } catch (err) {
    if (!fallbackDevices) throw err
    const payload = {
      exported_at: new Date().toISOString(),
      count: fallbackDevices.length,
      devices: fallbackDevices,
    }
    saveBlob(new Blob([JSON.stringify(payload, null, 2)], { type: 'application/json' }), `lantern-devices.${format}`)
    return fallbackDevices.length
  }
}

function saveBlob(blob: Blob, filename: string) {
  const objUrl = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = objUrl
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  window.setTimeout(() => URL.revokeObjectURL(objUrl), 1000)
}

// --- scan / system / health ---

export async function fetchScanStatus(): Promise<ScanStatus> {
  return request<ScanStatus>('/api/scan/status')
}

export async function fetchHealth(): Promise<HealthResponse> {
  return request<HealthResponse>('/api/health')
}

export async function fetchSystem(): Promise<SystemResponse> {
  return request<SystemResponse>('/api/system')
}

// --- notifications ---

export async function fetchNotifications(): Promise<NotificationsResponse> {
  const data = await request<NotificationsResponse>('/api/notifications')
  return { notifications: data.notifications ?? [], unread: data.unread ?? 0 }
}

export async function markNotificationRead(id: number): Promise<void> {
  await request(`/api/notifications/${id}/read`, { method: 'POST' })
}

export async function markAllNotificationsRead(): Promise<void> {
  await request('/api/notifications/read-all', { method: 'POST' })
}

// --- settings ---

export interface SettingsResponse {
  settings: Record<string, string>
}

export async function fetchSettings(): Promise<Record<string, string>> {
  const data = await request<SettingsResponse>('/api/settings')
  return data.settings ?? {}
}

export async function saveSetting(key: string, value: string): Promise<void> {
  await request(`/api/settings/${encodeURIComponent(key)}`, {
    method: 'PUT',
    body: JSON.stringify({ value }),
  })
}

// --- port mappings (UPnP) ---

export async function fetchPortMappings(): Promise<PortMappingsResponse> {
  return request<PortMappingsResponse>('/api/port-mappings')
}

/** Create a mapping. Throws ApiError (status 409 => conflict, 502 => router error). */
export async function createPortMapping(input: PortMappingCreateInput): Promise<PortMapping> {
  return request<PortMapping>('/api/port-mappings', {
    method: 'POST',
    body: JSON.stringify(input),
  })
}

export async function deletePortMapping(id: number, force = false): Promise<void> {
  const qs = force ? '?force=true' : ''
  await request(`/api/port-mappings/${encodeURIComponent(String(id))}${qs}`, { method: 'DELETE' })
}

/** Re-discover + reconcile mappings on the router. Returns the fresh list. */
export async function syncPortMappings(): Promise<PortMappingsResponse> {
  return request<PortMappingsResponse>('/api/port-mappings/sync', { method: 'POST' })
}

export async function renewPortMapping(id: number): Promise<PortMapping> {
  return request<PortMapping>(`/api/port-mappings/${encodeURIComponent(String(id))}/renew`, { method: 'POST' })
}

export type { NotificationItem }
