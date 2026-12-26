import { useCallback, useEffect, useRef, useState } from 'react'

/**
 * Long-press (≈500ms, stationary) gesture for touch devices. React Flow only
 * fires `onNodeContextMenu` for mouse right-clicks, and it swallows touch
 * events on the pane, so we listen natively in the capture phase on the
 * canvas wrapper. Finds the closest `.react-flow__node[data-id]` under the
 * finger and reports its id plus the touch coordinates. Also swallows the
 * compatibility mousedown/click emitted on release so a freshly opened menu
 * is not immediately closed by its own outside-click handler.
 */
export function useLongPress(
  onLongPress: (info: { nodeId: string | null; x: number; y: number }) => void,
  delay = 500,
) {
  // Callback ref so the effect re-runs when the canvas mounts later (e.g. after
  // the devices query resolves and the graph first appears).
  const [el, setEl] = useState<HTMLDivElement | null>(null)
  const ref = useCallback((node: HTMLDivElement | null) => setEl(node), [])
  const cbRef = useRef(onLongPress)
  cbRef.current = onLongPress

  useEffect(() => {
    if (!el) return
    let timer: number | undefined
    let start: { x: number; y: number; nodeId: string | null } | null = null
    // True after a long press fired, until a new real touch begins (e.g. a tap
    // on the menu that just opened). Used to swallow the compatibility
    // mousedown/click the browser synthesises on release, no matter how long
    // the finger stayed down — otherwise releasing after >~1s ghost-clicks a
    // menu item under the finger (closing the menu / triggering rename).
    let fired = false
    let swallowUntil = 0

    const clear = () => {
      if (timer !== undefined) {
        window.clearTimeout(timer)
        timer = undefined
      }
    }

    const onTouchStart = (e: TouchEvent) => {
      if (e.touches.length !== 1) {
        clear()
        start = null
        return
      }
      const t = e.touches[0]
      const target = e.target as HTMLElement | null
      // Do not hijack long presses on buttons/inputs inside the canvas.
      const interactive = target?.closest?.('button, a, input, select, textarea')
      if (interactive) {
        clear()
        start = null
        return
      }
      const nodeEl = target?.closest?.('.react-flow__node') as HTMLElement | null
      const nodeId = nodeEl?.getAttribute('data-id') ?? null
      start = { x: t.clientX, y: t.clientY, nodeId }
      clear()
      const sx = t.clientX
      const sy = t.clientY
      const id = nodeId
      timer = window.setTimeout(() => {
        timer = undefined
        if (!start) return
        fired = true
        swallowUntil = Date.now() + 5000
        try {
          if (navigator.vibrate) navigator.vibrate(12)
        } catch {
          /* vibrate unsupported */
        }
        cbRef.current({ nodeId: id, x: sx, y: sy })
      }, delay)
    }

    const onTouchMove = (e: TouchEvent) => {
      if (!start) return
      const t = e.touches[0]
      if (!t) return
      // Moving the finger = panning/dragging, cancel the long press.
      if (Math.abs(t.clientX - start.x) > 10 || Math.abs(t.clientY - start.y) > 10) clear()
    }

    const onTouchEnd = (e: TouchEvent) => {
      clear()
      start = null
      if (fired) {
        // Suppress the synthetic mouse events for this touch entirely where
        // the browser allows it (touchend is registered non-passive), and
        // keep the window-level swallow window active as a fallback.
        if (e.cancelable) e.preventDefault()
        fired = false
        swallowUntil = Date.now() + 700
      }
    }

    // A fresh single-finger touch (e.g. tapping a menu item) ends the swallow
    // window so the tap works normally.
    const onAnyTouchStart = (e: TouchEvent) => {
      if (e.touches.length === 1 && !start) {
        fired = false
        swallowUntil = 0
      }
    }

    el.addEventListener('touchstart', onTouchStart, { capture: true, passive: true })
    el.addEventListener('touchmove', onTouchMove, { capture: true, passive: true })
    el.addEventListener('touchend', onTouchEnd, { capture: true, passive: false })
    el.addEventListener('touchcancel', onTouchEnd, { capture: true, passive: false })
    window.addEventListener('touchstart', onAnyTouchStart, { capture: true, passive: true })
    // Window capture: must run before ContextMenu's own window-level
    // outside-click handler (and stop other listeners on the same target).
    const swallowHard = (e: Event) => {
      if (Date.now() < swallowUntil) {
        e.stopImmediatePropagation()
        e.stopPropagation()
        if (e.cancelable) e.preventDefault()
      }
    }
    window.addEventListener('mousedown', swallowHard, true)
    window.addEventListener('mouseup', swallowHard, true)
    window.addEventListener('click', swallowHard, true)
    return () => {
      clear()
      el.removeEventListener('touchstart', onTouchStart, { capture: true } as EventListenerOptions)
      el.removeEventListener('touchmove', onTouchMove, { capture: true } as EventListenerOptions)
      el.removeEventListener('touchend', onTouchEnd, { capture: true } as EventListenerOptions)
      el.removeEventListener('touchcancel', onTouchEnd, { capture: true } as EventListenerOptions)
      window.removeEventListener('touchstart', onAnyTouchStart, true)
      window.removeEventListener('mousedown', swallowHard, true)
      window.removeEventListener('mouseup', swallowHard, true)
      window.removeEventListener('click', swallowHard, true)
    }
  }, [delay, el])

  return ref
}
