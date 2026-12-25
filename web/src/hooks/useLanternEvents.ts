import { useEffect } from 'react'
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
 * toasts). EventSource auto-reconnects on transient failure.
 */
export function useLanternEvents({ onEvent, onStatus }: UseLanternEventsOptions = {}) {
  const queryClient = useQueryClient()

  useEffect(() => {
    let source: EventSource | null = null
    let retryTimer: number | undefined
    let disposed = false

    const connect = () => {
      if (disposed) return
      onStatus?.('connecting')
      source = new EventSource('/api/events')

      const handle = (raw: MessageEvent<string>) => {
        let parsed: LanternEvent
        try {
          parsed = JSON.parse(raw.data) as LanternEvent
        } catch {
          return
        }
        // Refresh caches based on event type.
        switch (parsed.type) {
          case 'notification':
            void queryClient.invalidateQueries({ queryKey: queryKeys.notifications })
            break
          case 'device':
            void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
            void queryClient.invalidateQueries({ queryKey: queryKeys.deviceEvents })
            break
          case 'scan':
            void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
            void queryClient.invalidateQueries({ queryKey: queryKeys.health })
            break
          case 'public_ip':
            void queryClient.invalidateQueries({ queryKey: queryKeys.health })
            break
          default:
            break
        }
        onEvent?.(parsed)
      }

      const named = ['notification', 'device', 'scan', 'public_ip', 'heartbeat', 'hello'] as const
      for (const name of named) {
        source.addEventListener(name, handle as EventListener)
      }

      source.onopen = () => onStatus?.('open')
      source.onerror = () => {
        onStatus?.('closed')
        // EventSource reconnects automatically, but if it was closed for good
        // (e.g. server down and browser gave up), retry manually.
        if (source && source.readyState === EventSource.CLOSED && !disposed) {
          source.close()
          source = null
          retryTimer = window.setTimeout(connect, 5000)
        }
      }
    }

    connect()

    return () => {
      disposed = true
      if (retryTimer) window.clearTimeout(retryTimer)
      source?.close()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [queryClient])
}
