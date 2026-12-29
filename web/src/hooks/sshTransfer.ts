import { useEffect, useRef } from 'react'
import type { SshTransferEvent } from '../api/ssh'

/**
 * Tiny module-level fan-out for SSE `ssh_transfer` events. `useLanternEvents`
 * is mounted for the whole app lifetime and emits here; the SSH Files tab
 * subscribes while visible (so progress keeps updating even when the user
 * switches between the terminal / files / connections tabs).
 */
const listeners = new Set<(ev: SshTransferEvent) => void>()

export function emitSshTransfer(ev: SshTransferEvent): void {
  for (const l of listeners) {
    try {
      l(ev)
    } catch {
      /* ignore listener errors */
    }
  }
}

export function useSshTransferEvents(cb: (ev: SshTransferEvent) => void): void {
  const ref = useRef(cb)
  ref.current = cb
  useEffect(() => {
    const listener = (ev: SshTransferEvent) => ref.current(ev)
    listeners.add(listener)
    return () => {
      listeners.delete(listener)
    }
  }, [])
}
