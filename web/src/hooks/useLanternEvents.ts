import { useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { LanternEvent } from '../api/types'
import { queryKeys } from './queries'

export type SseStatus = 'connecting' | 'open' | 'closed'

export interface UseLanternEventsOptions {
  onEvent?: (ev: LanternEvent) => void
  onStatus?: (status: SseStatus) => void
}

/**
 * Subscribes to GET /api/events (SSE). Incoming events invalidate the
 * relevant TanStack Query caches and are forwarded to onEvent (used for
 * toasts / local state). EventSource auto-reconnects on transient failure;
 * a manual reconnect timer covers the CLOSED state.
 */
export function useLanternEvents({ onEvent, onStatus }: UseLanternEventsOptions = {}) {
  const queryClient = useQueryClient()
  const onEventRef = useRef(onEvent)
  const onStatusRef = useRef(onStatus)
  onEventRef.current = onEvent
  onStatusRef.current = onStatus

  useEffect(() => {
    let source: EventSource | null = null
    let retryTimer: number | undefined
    let disposed = false
    let everOpened = false
    let attempts = 0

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
          const payload = parsed.payload as { device?: { id?: number } } | undefined
          const id = payload?.device?.id
          if (typeof id === 'number') {
            void queryClient.invalidateQueries({ queryKey: queryKeys.deviceIPsFor(id) })
          }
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
        default:
          break
      }
      onEventRef.current?.(parsed)
    }

    const connect = () => {
      if (disposed) return
      onStatusRef.current?.(everOpened ? 'connecting' : 'connecting')
      source = new EventSource('/api/events')

      const named = ['notification', 'device', 'scan', 'public_ip', 'upnp', 'heartbeat', 'hello'] as const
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
