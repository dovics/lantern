import { useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { LanternEvent, MetricsEventPayload, ServiceScanEvent } from '../api/types'
import { queryKeys } from './queries'
import { applyServiceScanEvent } from './serviceScan'
import { emitSshTransfer } from './sshTransfer'

export type SseStatus = 'connecting' | 'open' | 'closed'

export interface UseLanternEventsOptions {
  onEvent?: (ev: LanternEvent) => void
  onStatus?: (status: SseStatus) => void
  /**
   * SSE dropped (or failed to open) and GET /api/auth/status reports the
   * session is no longer authenticated — App bounces back to the login gate.
   */
  onAuthLost?: () => void
}

/**
 * Subscribes to GET /api/events (SSE). Incoming events invalidate the
 * relevant TanStack Query caches and are forwarded to onEvent (used for
 * toasts / local state). EventSource auto-reconnects on transient failure;
 * a manual reconnect timer covers the CLOSED state.
 */
export function useLanternEvents({ onEvent, onStatus, onAuthLost }: UseLanternEventsOptions = {}) {
  const queryClient = useQueryClient()
  const onEventRef = useRef(onEvent)
  const onStatusRef = useRef(onStatus)
  const onAuthLostRef = useRef(onAuthLost)
  onEventRef.current = onEvent
  onStatusRef.current = onStatus
  onAuthLostRef.current = onAuthLost

  useEffect(() => {
    let source: EventSource | null = null
    let retryTimer: number | undefined
    let disposed = false
    let everOpened = false
    let attempts = 0
    let authCheckSeq = 0

    // When the stream drops, ask the backend whether the session is still
    // valid. Only when /api/auth/status explicitly answers authenticated:false
    // (or 401) do we treat it as a logout; an unreachable / old backend keeps
    // the normal EventSource retry behaviour.
    const checkAuthAfterDrop = () => {
      const seq = ++authCheckSeq
      void (async () => {
        try {
          const res = await fetch('/api/auth/status', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
          if (seq !== authCheckSeq || disposed) return
          if (res.status === 401) {
            onAuthLostRef.current?.()
            return
          }
          if (!res.ok) return
          const ct = res.headers.get('content-type') ?? ''
          if (!ct.includes('json')) return
          const data = (await res.json()) as { authenticated?: boolean; setup_required?: boolean }
          if (seq !== authCheckSeq || disposed) return
          if (data && typeof data === 'object' && data.authenticated === false) {
            onAuthLostRef.current?.()
          }
        } catch {
          /* backend unreachable — keep retrying the stream */
        }
      })()
    }

    const handle = (raw: MessageEvent<string>) => {
      let parsed: LanternEvent
      try {
        parsed = JSON.parse(raw.data) as LanternEvent
      } catch {
        return
      }
      if (!parsed || typeof parsed !== 'object') return
      // Refresh caches based on event type.
      switch (parsed.type) {
        case 'notification':
          void queryClient.invalidateQueries({ queryKey: queryKeys.notifications })
          break
        case 'device': {
          void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
          void queryClient.invalidateQueries({ queryKey: queryKeys.deviceEvents })
          void queryClient.invalidateQueries({ queryKey: queryKeys.deviceIPs })
          const payload = parsed.payload as
            | { device?: { id?: number; link?: unknown; merged_into?: unknown; merged_devices?: unknown }; reason?: string }
            | undefined
          const id = payload?.device?.id
          if (typeof id === 'number') {
            void queryClient.invalidateQueries({ queryKey: queryKeys.deviceIPsFor(id) })
          }
          // Port-scan / rescan updates reuse `device` with reason "ports";
          // the service catalog derives from device data, so refresh it too.
          if (String(payload?.reason ?? '') === 'ports') {
            void queryClient.invalidateQueries({ queryKey: queryKeys.services })
          }
          // Link changes are broadcast as a full `device` payload carrying `link`
          // (reason "link_change"), and CurAddr updates use reason "cur_addr":
          // refresh the device-links list too for those.
          if (
            (payload?.device && 'link' in payload.device) ||
            /link|cur_addr/i.test(String(payload?.reason ?? ''))
          ) {
            void queryClient.invalidateQueries({ queryKey: queryKeys.deviceLinks })
          }
          // Duplicate-device merge changes reuse `device` with reason
          // "merge_change" (full Device carrying merged_into / merged_devices /
          // merge_blocked / group_online). Refresh the merge list and the link
          // list as well (a secondary member's tailnet link moves with the group).
          if (
            /merge/i.test(String(payload?.reason ?? '')) ||
            (payload?.device &&
              ('merged_into' in payload.device ||
                'merged_devices' in payload.device ||
                'merge_blocked' in payload.device))
          ) {
            void queryClient.invalidateQueries({ queryKey: queryKeys.deviceMerges })
            void queryClient.invalidateQueries({ queryKey: queryKeys.deviceLinks })
          }
          break
        }
        case 'device_link': {
          // Phase 5: link created/removed/recomputed. Unknown to older backends.
          void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
          void queryClient.invalidateQueries({ queryKey: queryKeys.deviceLinks })
          break
        }
        case 'scan':
          void queryClient.invalidateQueries({ queryKey: queryKeys.scan })
          void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
          void queryClient.invalidateQueries({ queryKey: queryKeys.system })
          void queryClient.invalidateQueries({ queryKey: queryKeys.health })
          break
        case 'public_ip':
          void queryClient.invalidateQueries({ queryKey: queryKeys.system })
          void queryClient.invalidateQueries({ queryKey: queryKeys.health })
          break
        case 'upnp':
          // Backend broadcasts on create/update/overwrite/delete/rebuild.
          void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
          void queryClient.invalidateQueries({ queryKey: queryKeys.system })
          void queryClient.invalidateQueries({ queryKey: queryKeys.health })
          break
        case 'metrics': {
          // Phase 2 metrics tick: payload { kind: "health|dns|speed|ipv6", at }.
          const kind = (parsed.payload as MetricsEventPayload | undefined)?.kind
          if (kind === 'health' || !kind) {
            void queryClient.invalidateQueries({ queryKey: queryKeys.healthTargets })
            void queryClient.invalidateQueries({ queryKey: ['health-summary'] })
            void queryClient.invalidateQueries({ queryKey: ['health-series'] })
          }
          if (kind === 'dns' || !kind) {
            void queryClient.invalidateQueries({ queryKey: ['dns-metrics'] })
          }
          if (kind === 'speed' || !kind) {
            void queryClient.invalidateQueries({ queryKey: ['speed-metrics'] })
          }
          if (kind === 'ipv6' || !kind) {
            void queryClient.invalidateQueries({ queryKey: queryKeys.ipv6 })
          }
          // Service catalog is derived from device data; refresh alongside metrics.
          void queryClient.invalidateQueries({ queryKey: queryKeys.services })
          break
        }
        case 'security': {
          // Phase 3 ARP/security event. Backend may emit `security` events with
          // an arbitrary payload; always refresh status, events and exposure.
          void queryClient.invalidateQueries({ queryKey: queryKeys.securityStatus })
          void queryClient.invalidateQueries({ queryKey: ['security-events'] })
          const p = parsed.payload as { kind?: string; risk?: string } | undefined
          if (!p?.kind || p.kind === 'exposure' || String(p.kind).startsWith('exposure') || p.risk) {
            void queryClient.invalidateQueries({ queryKey: queryKeys.exposure })
          }
          break
        }
        case 'webhook': {
          void queryClient.invalidateQueries({ queryKey: queryKeys.webhooks })
          break
        }
        case 'layout': {
          void queryClient.invalidateQueries({ queryKey: queryKeys.boards })
          break
        }
        case 'ssh_transfer': {
          // Device ↔ device transfer progress → fan out to the SSH Files tab.
          const ev = parsed.payload as Partial<import('../api/ssh').SshTransferEvent> | undefined
          if (ev && typeof ev === 'object' && typeof ev.transfer_id === 'number' && typeof ev.status === 'string') {
            emitSshTransfer({
              transfer_id: ev.transfer_id,
              status: ev.status,
              total_bytes: ev.total_bytes,
              transferred_bytes: ev.transferred_bytes,
              error: ev.error,
              finished_at: ev.finished_at,
            })
          }
          break
        }
        case 'service_scan': {
          // Manual service rescan progress (quick / full port scan).
          const ev = parsed.payload as ServiceScanEvent | undefined
          if (ev && typeof ev === 'object') {
            applyServiceScanEvent(ev)
            const done = ev.running === false || ev.phase === 'done'
            if (done) {
              void queryClient.invalidateQueries({ queryKey: queryKeys.services })
              void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
              void queryClient.invalidateQueries({ queryKey: queryKeys.scan })
            }
          }
          break
        }
        default:
          break
      }
      onEventRef.current?.(parsed)
    }

    const connect = () => {
      if (disposed) return
      onStatusRef.current?.(everOpened ? 'connecting' : 'connecting')
      source = new EventSource('/api/events')

      const named = ['notification', 'device', 'device_link', 'scan', 'service_scan', 'public_ip', 'upnp', 'metrics', 'security', 'webhook', 'layout', 'ssh_transfer', 'heartbeat', 'hello'] as const
      for (const name of named) {
        source.addEventListener(name, handle as EventListener)
      }
      // Catch any unnamed / future event types as well.
      source.onmessage = (e) => handle(e as MessageEvent<string>)

      source.onopen = () => {
        everOpened = true
        attempts = 0
        onStatusRef.current?.('open')
      }
      source.onerror = () => {
        onStatusRef.current?.('closed')
        checkAuthAfterDrop()
        // If the browser gave up on the stream (CLOSED), retry with backoff.
        if (source && source.readyState === EventSource.CLOSED && !disposed) {
          source.close()
          source = null
          attempts += 1
          const delay = Math.min(15_000, 2_000 * Math.pow(1.6, Math.min(attempts, 6)))
          retryTimer = window.setTimeout(connect, delay)
        }
      }
    }

    connect()

    return () => {
      disposed = true
      if (retryTimer) window.clearTimeout(retryTimer)
      source?.close()
    }
  }, [queryClient])
}
