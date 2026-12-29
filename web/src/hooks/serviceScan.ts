import { useSyncExternalStore } from 'react'
import type { ServiceRescanInput, ServiceRescanResponse, ServiceScanEvent } from '../api/types'

/**
 * Lightweight module-level store for the manual service scan (quick / full
 * port scan) progress. `useLanternEvents` feeds it `service_scan` SSE events
 * and ServicesView renders it; keeping it outside React lets the progress
 * survive tab switches and lets any component read the current state.
 */
export interface ServiceScanState {
  /** Whether this backend implements POST /api/services/rescan. */
  support: 'unknown' | 'supported' | 'unsupported'
  /** True while a scan is reported as running. */
  active: boolean
  scanId?: number
  mode?: 'quick' | 'full' | string
  scope?: string
  /** Device ids covered by the scan (from the 202 response). */
  deviceIds?: number[]
  /** Device currently being scanned (from SSE events). */
  deviceId?: number
  phase?: string
  donePorts?: number
  totalPorts?: number
  /** Open ports discovered so far (from SSE events). */
  openPorts?: number[]
  error?: string
  startedAt?: number
  finishedAt?: number
  /** Client clock (ms) when the scan was started locally. */
  startedAtLocal?: number
  /** Client clock (ms) of the last progress update (SSE or local). */
  updatedAt?: number
  /** Increments each time a scan ends (done / error / timeout). */
  finishSeq: number
  finishKind?: 'done' | 'error' | 'timeout'
  finishScanId?: number
  finishMode?: string
  finishDeviceIds?: number[]
  finishOpenPorts?: number[]
  /** Total open ports summed across all devices in the final done event. */
  finishFoundPorts?: number
  finishError?: string
  /** Last scope picked locally (remembered between clicks). */
  lastScope?: 'lan' | 'all' | 'tailnet'
}

let state: ServiceScanState = {
  support: 'unknown',
  active: false,
  finishSeq: 0,
}

const listeners = new Set<() => void>()

export function getServiceScanState(): ServiceScanState {
  return state
}

export function subscribeServiceScan(listener: () => void): () => void {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

function emit() {
  for (const l of listeners) l()
}

export function useServiceScanState(): ServiceScanState {
  return useSyncExternalStore(subscribeServiceScan, getServiceScanState, getServiceScanState)
}

/**
 * True when a failed rescan request means "this backend does not implement
 * manual service scans". Go's SPA fallback answers POST with 405 plain text
 * ("method not allowed"), a truly old backend may answer 404 with no JSON
 * `{error}` body. A JSON `{error}` 404 is a real "device not found" instead.
 */
export function isRescanUnsupportedError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  const status = (err as { status?: number }).status
  const body = (err as { body?: unknown }).body
  const hasJsonError = Boolean(body && typeof body === 'object' && typeof (body as { error?: unknown }).error === 'string')
  if (status === 405 || status === 501) return true
  if (status === 503 && !hasJsonError) return true
  if (status === 404 && !hasJsonError) return true
  return false
}

export function markRescanUnsupported() {
  if (state.support === 'unsupported') return
  state = { ...state, support: 'unsupported', active: false, updatedAt: Date.now() }
  emit()
}

let probeStarted = false

/**
 * One-time capability probe for POST /api/services/rescan. Sends an
 * intentionally invalid scope: a backend with the route validates it and
 * answers 400 `{error}` (no scan is started, no side effects); an older
 * backend answers 405/404 (SPA fallback) or 503 (monitor disabled) — treat
 * those as unsupported so the scan UI stays hidden. Network errors keep the
 * current state (demo/offline: buttons stay hidden as `unknown` → retried on
 * next ServicesView mount).
 */
export function probeRescanSupport(): void {
  if (probeStarted || state.support !== 'unknown') return
  probeStarted = true
  void (async () => {
    try {
      const res = await fetch('/api/services/rescan', {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          Accept: 'application/json',
          'Content-Type': 'application/json',
          'X-Lantern-Csrf': '1',
        },
        body: JSON.stringify({ scope: '__lantern_probe__' }),
      })
      if (res.status === 400 || res.status === 202 || res.status === 409) {
        const ct = res.headers.get('content-type') ?? ''
        if (ct.includes('json')) {
          state = { ...state, support: 'supported' }
          emit()
          return
        }
      }
      if (res.status === 404 || res.status === 405 || res.status === 501 || res.status === 503) {
        // 503 could be "monitor not running" with JSON error on a new backend;
        // either way scanning is unavailable right now.
        state = { ...state, support: 'unsupported' }
        emit()
        return
      }
      // Unexpected answer (e.g. an HTML 200 SPA fallback): unsupported.
      state = { ...state, support: 'unsupported' }
      emit()
    } catch {
      // Offline / demo: leave as unknown; the next mount retries.
      probeStarted = false
    }
  })()
}

/** Record a locally started scan (after POST /api/services/rescan returned 202). */
export function beginServiceScan(input: ServiceRescanInput, res: ServiceRescanResponse) {
  const prev = state
  // If SSE events for this scan already finished (very fast scan), or already
  // started arriving, don't clobber the progress.
  if (!prev.active && res.scan_id != null && prev.finishScanId === res.scan_id) return
  if (prev.active && res.scan_id != null && prev.scanId === res.scan_id) return
  const now = Date.now()
  const deviceIds = res.device_ids ?? (input.device_id != null ? [input.device_id] : undefined)
  state = {
    ...prev,
    support: 'supported',
    active: res.running !== false,
    scanId: res.scan_id,
    mode: String(res.mode || input.mode || 'quick'),
    scope: res.scope ?? input.scope,
    deviceIds,
    deviceId: input.device_id ?? deviceIds?.[0],
    phase: 'port_scan',
    donePorts: 0,
    totalPorts: res.total_ports,
    openPorts: [],
    error: undefined,
    startedAt: undefined,
    finishedAt: undefined,
    startedAtLocal: now,
    updatedAt: now,
    finishKind: undefined,
    finishError: undefined,
    lastScope:
      input.mode === 'full' || input.device_id != null
        ? prev.lastScope
        : ((input.scope as ServiceScanState['lastScope']) ?? prev.lastScope),
  }
  emit()
}

/**
 * Apply a `service_scan` SSE event. Running events update the progress;
 * terminal events (`running:false` or `phase:"done"`) close the scan and bump
 * `finishSeq` so the UI can toast / refresh once.
 */
export function applyServiceScanEvent(ev: ServiceScanEvent) {
  if (!ev || typeof ev !== 'object') return
  const prev = state
  // Ignore stale events from a different scan while one is active.
  if (prev.active && prev.scanId != null && ev.scan_id != null && ev.scan_id !== prev.scanId) return
  const running = ev.running !== false && ev.phase !== 'done'
  if (running) {
    // A terminal event for this scan already closed it: ignore late progress.
    if (!prev.active && ev.scan_id != null && prev.finishScanId === ev.scan_id) return
    const openPorts = Array.isArray(ev.open_ports) ? ev.open_ports : prev.openPorts
    state = {
      ...prev,
      support: 'supported',
      active: true,
      scanId: ev.scan_id ?? prev.scanId,
      deviceId: ev.device_id ?? prev.deviceId,
      phase: ev.phase ?? prev.phase ?? 'port_scan',
      donePorts: ev.done_ports ?? prev.donePorts,
      totalPorts: ev.total_ports ?? prev.totalPorts,
      openPorts,
      startedAt: ev.started_at ?? prev.startedAt,
      startedAtLocal: prev.active ? prev.startedAtLocal : Date.now(),
      updatedAt: Date.now(),
      error: ev.error ?? prev.error,
    }
    emit()
    return
  }
  // Terminal event. Deduplicate an already-finished scan.
  if (ev.scan_id != null && prev.finishScanId === ev.scan_id && !prev.active) return
  const kind: ServiceScanState['finishKind'] = ev.error ? 'error' : 'done'
  const evOpenPorts = Array.isArray(ev.open_ports) && ev.open_ports.length > 0 ? ev.open_ports : undefined
  const openPorts = evOpenPorts ?? prev.openPorts
  const results = Array.isArray(ev.results) ? ev.results : undefined
  const finishFoundPorts = results
    ? results.reduce((n, r) => n + (Array.isArray(r?.open_ports) ? r.open_ports.length : 0), 0)
    : undefined
  const sameScan = prev.active && (prev.scanId == null || ev.scan_id == null || prev.scanId === ev.scan_id)
  state = {
    ...prev,
    support: 'supported',
    active: false,
    scanId: ev.scan_id ?? prev.scanId,
    deviceId: ev.device_id ?? prev.deviceId,
    phase: 'done',
    donePorts: ev.done_ports ?? prev.donePorts,
    totalPorts: ev.total_ports ?? prev.totalPorts,
    openPorts,
    startedAt: ev.started_at ?? prev.startedAt,
    finishedAt: ev.finished_at ?? Math.floor(Date.now() / 1000),
    updatedAt: Date.now(),
    error: ev.error,
    finishSeq: prev.finishSeq + 1,
    finishKind: kind,
    finishError: ev.error,
    finishScanId: ev.scan_id ?? prev.scanId,
    finishMode: sameScan ? prev.mode : undefined,
    finishDeviceIds: sameScan
      ? (prev.deviceIds ?? (prev.deviceId != null ? [prev.deviceId] : undefined))
      : ev.device_id != null
        ? [ev.device_id]
        : undefined,
    finishOpenPorts: openPorts,
    finishFoundPorts,
  }
  emit()
}

/** Stop waiting locally (timeout fallback) and bump finishSeq. */
export function finishServiceScanLocally(kind: 'timeout' | 'error', message?: string) {
  const prev = state
  if (!prev.active) return
  state = {
    ...prev,
    active: false,
    error: message,
    updatedAt: Date.now(),
    finishSeq: prev.finishSeq + 1,
    finishKind: kind,
    finishError: message,
    finishScanId: prev.scanId,
    finishMode: prev.mode,
    finishDeviceIds: prev.deviceIds ?? (prev.deviceId != null ? [prev.deviceId] : undefined),
    finishOpenPorts: prev.openPorts,
  }
  emit()
}

/** Test-only / app-reset helper (not used in normal UI flows). */
export function resetServiceScanState() {
  probeStarted = false
  state = { support: 'unknown', active: false, finishSeq: state.finishSeq }
  emit()
}
