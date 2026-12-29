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
  TopologyBoard,
  TopologyBoardsResponse,
  BoardInput,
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

/**
 * Hook invoked whenever any authenticated API request answers 401 (session
 * expired / logged out elsewhere). Registered by App.tsx to bounce back to the
 * login gate. Must not throw.
 */
let unauthorizedHandler: (() => void) | null = null

export function setOnUnauthorized(handler: (() => void) | null): void {
  unauthorizedHandler = handler
}

function isCsrfExempt(path: string): boolean {
  // /api/auth/* and /api/health are public; sending the header is harmless but
  // unnecessary. Keep it uniform for all non-GET /api/* calls per the contract.
  return false
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const method = (init?.method ?? 'GET').toUpperCase()
  const isMutation = method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS'
  const extraHeaders = (init?.headers as Record<string, string> | undefined) ?? {}
  let res: Response
  try {
    res = await fetch(path, {
      credentials: 'same-origin',
      ...init,
      headers: {
        Accept: 'application/json',
        ...(init?.body ? { 'Content-Type': 'application/json' } : {}),
        ...(isMutation && !isCsrfExempt(path) ? { 'X-Lantern-Csrf': '1' } : {}),
        ...extraHeaders,
      },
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
    if (res.status === 401 && !path.startsWith('/api/auth/')) {
      try {
        unauthorizedHandler?.()
      } catch {
        /* ignore handler errors */
      }
    }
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

// --- Phase 2: services, network health, DNS, speed, IPv6 ---

import type {
  DnsMetricsResponse,
  DnsTestResponse,
  HealthCheckResponse,
  HealthSeriesResponse,
  HealthSummaryResponse,
  HealthTargetsResponse,
  Ipv6MetricsResponse,
  ServiceRescanInput,
  ServiceRescanResponse,
  ServicesResponse,
  SpeedMetricsResponse,
  SpeedTestMode,
  SpeedTestStartResponse,
} from './types'

/**
 * Phase 2 endpoints are optional. Older backends have no such routes and may
 * answer with the SPA HTML fallback (HTTP 200 text/html) — treat any non-object
 * payload as "endpoint not implemented" so the UI shows its graceful empty state.
 */
async function p2Request<T>(path: string, init?: RequestInit): Promise<T> {
  const data = await request<T>(path, init)
  if (data == null || typeof data !== 'object') {
    throw new ApiError(404, 'Phase 2 API 尚未就绪', undefined)
  }
  return data
}

export async function fetchServices(params?: { network?: string; kind?: string }): Promise<ServicesResponse> {
  const q = new URLSearchParams()
  if (params?.network && params.network !== 'all') q.set('network', params.network)
  if (params?.kind && params.kind !== 'all') q.set('kind', params.kind)
  const qs = q.toString()
  const data = await p2Request<ServicesResponse>(`/api/services${qs ? `?${qs}` : ''}`)
  return {
    services: Array.isArray(data?.services) ? data.services : [],
    count: data?.count ?? (Array.isArray(data?.services) ? data.services.length : 0),
    by_kind: data?.by_kind,
    devices_scanned: data?.devices_scanned,
    updated_at: data?.updated_at,
  }
}

/**
 * Trigger a manual service port scan (POST /api/services/rescan).
 * `quick` scans the configured fingerprint ports on LAN devices (or a single
 * device), `full` scans all 1-65535 ports on one LAN device.
 * Throws ApiError on 400/404/409 (409 = a service scan is already running).
 * Older backends answer 404/405 (or the SPA HTML fallback) — callers degrade.
 */
export async function rescanServices(input: ServiceRescanInput = {}): Promise<ServiceRescanResponse> {
  const body: Record<string, number | string> = {}
  if (input.device_id != null) body.device_id = input.device_id
  if (input.scope) body.scope = input.scope
  if (input.mode) body.mode = input.mode
  if (input.ports) body.ports = input.ports
  const data = await request<ServiceRescanResponse>('/api/services/rescan', {
    method: 'POST',
    body: JSON.stringify(body),
  })
  if (data == null || typeof data !== 'object') {
    throw new ApiError(404, '服务扫描接口尚未就绪', undefined)
  }
  return data
}

export async function fetchHealthTargets(): Promise<HealthTargetsResponse> {
  const data = await p2Request<HealthTargetsResponse>('/api/metrics/health/targets')
  return {
    targets: Array.isArray(data?.targets) ? data.targets : [],
    max_targets: data?.max_targets,
    interval_sec: data?.interval_sec,
    updated_at: data?.updated_at,
  }
}

export async function saveHealthTargets(deviceIds: number[]): Promise<HealthTargetsResponse> {
  const data = await p2Request<HealthTargetsResponse>('/api/metrics/health/targets', {
    method: 'PUT',
    body: JSON.stringify({ device_ids: deviceIds }),
  })
  return {
    targets: Array.isArray(data?.targets) ? data.targets : [],
    max_targets: data?.max_targets,
    interval_sec: data?.interval_sec,
    updated_at: data?.updated_at,
  }
}

export async function runHealthCheck(): Promise<HealthCheckResponse> {
  return request<HealthCheckResponse>('/api/metrics/health/check', { method: 'POST' })
}

export async function fetchHealthSummary(range: string): Promise<HealthSummaryResponse> {
  const data = await p2Request<HealthSummaryResponse>(`/api/metrics/health/summary?range=${encodeURIComponent(range)}`)
  return { range: data?.range ?? range, targets: Array.isArray(data?.targets) ? data.targets : [], updated_at: data?.updated_at }
}

export async function fetchHealthSeries(
  target: { deviceId?: number; targetIp?: string },
  range: string,
): Promise<HealthSeriesResponse> {
  const q = new URLSearchParams()
  if (target.deviceId != null) q.set('device_id', String(target.deviceId))
  else if (target.targetIp) q.set('target_ip', target.targetIp)
  q.set('range', range)
  const data = await p2Request<HealthSeriesResponse>(`/api/metrics/health/series?${q.toString()}`)
  return { ...data, points: Array.isArray(data?.points) ? data.points : [] }
}

export async function fetchDnsMetrics(range: string): Promise<DnsMetricsResponse> {
  const data = await p2Request<DnsMetricsResponse>(`/api/metrics/dns?range=${encodeURIComponent(range)}`)
  return { ...data, series: Array.isArray(data?.series) ? data.series : [] }
}

export async function runDnsTest(): Promise<DnsTestResponse> {
  const data = await p2Request<DnsTestResponse>('/api/metrics/dns/test', { method: 'POST' })
  return { ...data, results: Array.isArray(data?.results) ? data.results : [] }
}

export async function fetchSpeedMetrics(range: string): Promise<SpeedMetricsResponse> {
  const data = await p2Request<SpeedMetricsResponse>(`/api/metrics/speed?range=${encodeURIComponent(range)}`)
  return { ...data, series: Array.isArray(data?.series) ? data.series : [] }
}

/**
 * Trigger a speed test. Without `mode` (or mode 'both') the backend measures
 * download + upload; `mode: 'down'` runs the legacy download-only test. Older
 * backends ignore the body and always run download-only.
 */
export async function startSpeedTest(mode?: SpeedTestMode): Promise<SpeedTestStartResponse> {
  const init: RequestInit = { method: 'POST' }
  if (mode && mode !== 'both') init.body = JSON.stringify({ mode })
  return request<SpeedTestStartResponse>('/api/metrics/speed/test', init)
}

export async function fetchIpv6Metrics(): Promise<Ipv6MetricsResponse> {
  const data = await p2Request<Ipv6MetricsResponse>('/api/metrics/ipv6')
  return {
    ...data,
    host: data?.host ?? {},
    devices: Array.isArray(data?.devices) ? data.devices : [],
    neighbors_without_device: Array.isArray(data?.neighbors_without_device) ? data.neighbors_without_device : [],
    notes: Array.isArray(data?.notes) ? data.notes : [],
    recommendations: Array.isArray(data?.recommendations) ? data.recommendations : [],
  }
}

export async function runIpv6Check(): Promise<Ipv6MetricsResponse> {
  const data = await p2Request<Ipv6MetricsResponse>('/api/metrics/ipv6/check', { method: 'POST' })
  return {
    ...data,
    host: data?.host ?? {},
    devices: Array.isArray(data?.devices) ? data.devices : [],
    neighbors_without_device: Array.isArray(data?.neighbors_without_device) ? data.neighbors_without_device : [],
    notes: Array.isArray(data?.notes) ? data.notes : [],
    recommendations: Array.isArray(data?.recommendations) ? data.recommendations : [],
  }
}

// --- Phase 3: security center, exposure, webhooks ---

import type {
  ExposureReport,
  SecurityEventsResponse,
  WebhookDeliveriesResponse,
  SecurityStatusResponse,
  Webhook,
  WebhookEventsResponse,
  WebhookInput,
  WebhooksResponse,
  WebhookTestResult,
} from './types'

export async function fetchSecurityStatus(): Promise<SecurityStatusResponse> {
  return p2Request<SecurityStatusResponse>('/api/security/status')
}

export async function fetchSecurityEvents(params?: {
  range?: string
  kind?: string
  severity?: string
  limit?: number
}): Promise<SecurityEventsResponse> {
  const q = new URLSearchParams()
  if (params?.range) q.set('range', params.range)
  if (params?.kind) q.set('kind', params.kind)
  if (params?.severity) q.set('severity', params.severity)
  if (params?.limit) q.set('limit', String(params.limit))
  const qs = q.toString()
  const data = await p2Request<SecurityEventsResponse>(`/api/security/events${qs ? `?${qs}` : ''}`)
  return {
    ...data,
    events: Array.isArray(data?.events) ? data.events : [],
    count: data?.count ?? (Array.isArray(data?.events) ? data.events.length : 0),
  }
}

export async function acceptGatewayBaseline(): Promise<SecurityStatusResponse> {
  return p2Request<SecurityStatusResponse>('/api/security/gateway/accept', { method: 'POST' })
}

export async function ackSecurityEvent(id: number): Promise<void> {
  await request(`/api/security/events/${encodeURIComponent(String(id))}/ack`, { method: 'POST' })
}

export async function ackAllSecurityEvents(): Promise<void> {
  await request('/api/security/ack-all', { method: 'POST' })
}

function normalizeExposure(data: ExposureReport): ExposureReport {
  return {
    ...data,
    mappings: Array.isArray(data?.mappings) ? data.mappings : [],
    local_listeners: Array.isArray(data?.local_listeners) ? data.local_listeners : [],
    notes: Array.isArray(data?.notes) ? data.notes : [],
    vm: data?.vm ?? {},
    summary: data?.summary ?? {},
  }
}

export async function fetchExposure(): Promise<ExposureReport> {
  return normalizeExposure(await p2Request<ExposureReport>('/api/security/exposure'))
}

export async function runExposureCheck(): Promise<ExposureReport> {
  return normalizeExposure(await p2Request<ExposureReport>('/api/security/exposure/check', { method: 'POST' }))
}

function normalizeWebhooks(data: WebhooksResponse): WebhooksResponse {
  const list = Array.isArray(data?.webhooks) ? data.webhooks : []
  return {
    webhooks: list.map((w) => ({ ...w, events: Array.isArray(w?.events) ? w.events : [] })),
    count: data?.count ?? list.length,
    available: data?.available,
    reason: data?.reason,
  }
}

export async function fetchWebhooks(): Promise<WebhooksResponse> {
  return normalizeWebhooks(await p2Request<WebhooksResponse>('/api/webhooks'))
}

export async function fetchWebhookEvents(): Promise<WebhookEventsResponse> {
  const data = await p2Request<WebhookEventsResponse>('/api/webhooks/events')
  return { events: Array.isArray(data?.events) ? data.events : [] }
}

export async function createWebhook(input: WebhookInput): Promise<Webhook> {
  return p2Request<Webhook>('/api/webhooks', { method: 'POST', body: JSON.stringify(input) })
}

export async function updateWebhook(id: number, patch: Partial<WebhookInput>): Promise<Webhook> {
  return p2Request<Webhook>(`/api/webhooks/${encodeURIComponent(String(id))}`, {
    method: 'PUT',
    body: JSON.stringify(patch),
  })
}

export async function deleteWebhook(id: number): Promise<void> {
  await request(`/api/webhooks/${encodeURIComponent(String(id))}`, { method: 'DELETE' })
}

export async function testWebhook(id: number): Promise<WebhookTestResult> {
  const data = await p2Request<WebhookTestResult>(`/api/webhooks/${encodeURIComponent(String(id))}/test`, { method: 'POST' })
  return { ...data, ok: Boolean(data?.ok) }
}

export async function fetchWebhookDeliveries(id: number, limit = 10): Promise<WebhookDeliveriesResponse> {
  const data = await p2Request<WebhookDeliveriesResponse>(
    `/api/webhooks/${encodeURIComponent(String(id))}/deliveries?limit=${limit}`,
  )
  return { deliveries: Array.isArray(data?.deliveries) ? data.deliveries : [], count: data?.count ?? 0 }
}

// --- Phase 4: custom topology boards ---

function normalizeBoard(raw: TopologyBoard): TopologyBoard {
  const positions: Record<string, { x: number; y: number }> = {}
  const src = raw?.positions
  if (src && typeof src === 'object') {
    for (const [k, p] of Object.entries(src)) {
      if (p && Number.isFinite(p.x) && Number.isFinite(p.y)) positions[k] = { x: p.x, y: p.y }
    }
  }
  const hiddenRaw = Array.isArray(raw?.hidden) ? raw.hidden : []
  const hiddenSeen = new Set<string>()
  for (const v of hiddenRaw) {
    if (v == null) continue
    const str = String(v).trim()
    if (/^\d+$/.test(str) && !hiddenSeen.has(str)) hiddenSeen.add(str)
  }
  const hidden = [...hiddenSeen].sort((a, b) => Number(a) - Number(b))
  return {
    ...raw,
    positions: positions,
    hidden: hidden,
    hidden_count: raw?.hidden_count ?? hidden.length,
    hidden_supported: Array.isArray(raw?.hidden) || raw?.hidden_count != null,
    device_count: raw?.device_count ?? Object.keys(positions).length,
  }
}

export async function fetchBoards(): Promise<TopologyBoardsResponse> {
  const data = await p2Request<TopologyBoardsResponse>('/api/topology/boards')
  return {
    boards: Array.isArray(data?.boards) ? data.boards.map(normalizeBoard) : [],
    count: data?.count ?? (Array.isArray(data?.boards) ? data.boards.length : 0),
  }
}

export async function createBoard(input: BoardInput): Promise<TopologyBoard> {
  const body: BoardInput = { name: input.name ?? '' }
  if (input.positions) body.positions = input.positions
  if (input.hidden) body.hidden = input.hidden
  const data = await request<TopologyBoard>('/api/topology/boards', { method: 'POST', body: JSON.stringify(body) })
  return normalizeBoard(data)
}

export async function updateBoard(id: number, patch: BoardInput): Promise<TopologyBoard> {
  const body: BoardInput = {}
  if (patch.name !== undefined) body.name = patch.name
  if (patch.positions !== undefined) body.positions = patch.positions
  if (patch.hidden !== undefined) body.hidden = patch.hidden
  const data = await request<TopologyBoard>(`/api/topology/boards/${encodeURIComponent(String(id))}`, {
    method: 'PUT',
    body: JSON.stringify(body),
  })
  return normalizeBoard(data)
}

export async function deleteBoard(id: number): Promise<void> {
  await request(`/api/topology/boards/${encodeURIComponent(String(id))}`, { method: 'DELETE' })
}

// --- Phase 5: LAN ↔ Tailscale device links ---

import type { DeviceLinkUpdateInput, DeviceLinkUpdateResponse, DeviceLinksResponse } from './types'

export type { DeviceLinkUpdateInput }

/**
 * GET /api/device-links — all links between LAN and tailnet devices.
 * Optional backend feature: 404/501 (or a non-object payload) means the
 * endpoint is not implemented yet; callers should treat that as "no links UI"
 * (p2Request throws an ApiError with status 404 / the backend status).
 */
export async function fetchDeviceLinks(): Promise<DeviceLinksResponse> {
  const data = await p2Request<DeviceLinksResponse>('/api/device-links')
  const links = Array.isArray(data?.links) ? data.links : []
  return { links, count: data?.count ?? links.length }
}

/**
 * POST /api/device-links — manually link / unlink / restore auto linking.
 * Throws ApiError on 400/404/503 with the backend `error` message.
 */
export async function updateDeviceLink(input: DeviceLinkUpdateInput): Promise<DeviceLinkUpdateResponse> {
  const body: Record<string, number | string> = { action: input.action }
  if (input.lan_device_id != null) body.lan_device_id = input.lan_device_id
  if (input.tailnet_device_id != null) body.tailnet_device_id = input.tailnet_device_id
  const data = await request<DeviceLinkUpdateResponse>('/api/device-links', {
    method: 'POST',
    body: JSON.stringify(body),
  })
  if (data == null || typeof data !== 'object') {
    throw new ApiError(404, '设备关联接口尚未提供', undefined)
  }
  return data
}

// --- Phase 6: duplicate LAN device (random MAC) merging ---

import type { DeviceMergeUpdateInput, DeviceMergeUpdateResponse, DeviceMergesResponse } from './types'

export type { DeviceMergeUpdateInput }

/**
 * GET /api/device-merges — merge records (active merges + manual split blocks).
 * Optional backend feature: 404/501 means the endpoint is not implemented; UI
 * treats that as "no merge controls" and renders the plain device list.
 */
export async function fetchDeviceMerges(): Promise<DeviceMergesResponse> {
  const data = await p2Request<DeviceMergesResponse>('/api/device-merges')
  const merges = Array.isArray(data?.merges) ? data.merges : []
  return { merges, count: data?.count ?? merges.length }
}

/**
 * POST /api/device-merges — manually merge (`link`) / split (`unlink`) /
 * restore automatic merging (`auto`). Throws ApiError with the backend
 * Chinese `error` message on failure.
 */
export async function updateDeviceMerge(input: DeviceMergeUpdateInput): Promise<DeviceMergeUpdateResponse> {
  const body: Record<string, number | string> = { action: input.action }
  if (input.primary_device_id != null) body.primary_device_id = input.primary_device_id
  if (input.merged_device_id != null) body.merged_device_id = input.merged_device_id
  const data = await request<DeviceMergeUpdateResponse>('/api/device-merges', {
    method: 'POST',
    body: JSON.stringify(body),
  })
  if (data == null || typeof data !== 'object') {
    throw new ApiError(404, '设备合并接口尚未提供', undefined)
  }
  return data
}
