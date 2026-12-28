import { useSyncExternalStore } from 'react'
import type { ServiceRescanInput, ServiceRescanResponse, ServiceScanEvent } from '../api/types'

/**
 * Lightweight module-level store for the manual service scan (quick / full
 * port scan) progress. `useLanternEvents` feeds it `service_scan` SSE events
 * and ServicesView renders it; keeping it outside React lets the progress
 * survive tab switches and lets any component read the current state.
 */
export interface ServiceScanState {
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
  finishError?: string
  /**
   * True once the backend answered 404/405/501 to /api/services/rescan —
   * an older backend without the manual scan feature. Scan UI is hidden.
   */
  unsupported: boolean
  /** Last scope picked locally (remembered between clicks). */
  lastScope?: 'lan' | 'all' | 'tailnet'
}

let state: ServiceScanState = {
  active: false,
  finishSeq: 0,
  unsupported: false,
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

/** Record a locally started scan (after POST /api/services/rescan returned 202). */
export function beginServiceScan(input: ServiceRescanInput, res: ServiceRescanResponse) {
  const now = Date.now()
  const deviceIds = res.device_ids ?? (input.device_id != null ? [input.device_id] : undefined)
  state = {
    ...state,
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
        ? state.lastScope
        : (input.scope as ServiceScanState['lastScope']) ?? state.lastScope,
    unsupported: false,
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
    const openPorts = Array.isArray(ev.open_ports) ? ev.open_ports : prev.openPorts
    state = {
      ...prev,
      active: true,
      scanId: ev.scan_id ?? prev.scanId,
      deviceId: ev.device_id ?? prev.deviceId,
      phase: ev.phase ?? prev.phase ?? 'port_scan',
      donePorts: ev.done_ports ?? prev.donePorts,
      totalPorts: ev.total_ports ?? prev.totalPorts,
      openPorts,
      startedAt: ev.started_at ?? prev.startedAt,
      updatedAt: Date.now(),
      error: ev.error ?? prev.error,
    }
    emit()
    return
  }
  // Terminal event. Ignore if we never saw this scan as active (e.g. a late
  // duplicate after finishing).
  if (!prev.active) return
  const kind: ServiceScanState['finishKind'] = ev.error ? 'error' : 'done'
  const openPorts = Array.isArray(ev.open_ports) ? ev.open_ports : prev.openPorts
  state = {
    ...prev,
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
    finishMode: prev.mode,
    finishDeviceIds: prev.deviceIds ?? (prev.deviceId != null ? [prev.deviceId] : undefined),
    finishOpenPorts: openPorts,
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

/** Mark the manual rescan API as unsupported by this backend (404/405/501). */
export function markRescanUnsupported() {
  if (state.unsupported) return
  state = { ...state, unsupported: true, active: false, updatedAt: Date.now() }
  emit()
}

/** Test-only / app-reset helper (not used in normal UI flows). */
export function resetServiceScanState() {
  state = { active: false, finishSeq: state.finishSeq, unsupported: false }
  emit()
}
