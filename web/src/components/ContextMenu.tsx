import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { AnimatePresence, motion } from 'framer-motion'
import type { LucideIcon } from 'lucide-react'
import { ChevronRight } from 'lucide-react'

export interface MenuItem {
  id: string
  label: string
  icon?: LucideIcon
  hint?: string
  danger?: boolean
  disabled?: boolean
  /** Renders a separator line before this item. */
  separatorBefore?: boolean
  /** Nested submenu items. */
  children?: MenuItem[]
  onSelect?: () => void
}

interface ContextMenuProps {
  /** Viewport coordinates where the menu was requested; null = closed. */
  point: { x: number; y: number } | null
  items: MenuItem[]
  onClose: () => void
  /** Optional header label shown at the top of the menu. */
  title?: string
}

/**
 * Dark-glass context menu rendered in a portal. Clamped to the viewport,
 * closes on outside click, Escape, scroll, or window blur.
 */
export function ContextMenu({ point, items, onClose, title }: ContextMenuProps) {
  const ref = useRef<HTMLDivElement>(null)
  const subRef = useRef<HTMLDivElement>(null)
  const [pos, setPos] = useState<{ x: number; y: number } | null>(null)
  const [openSub, setOpenSub] = useState<string | null>(null)
  // Desktop fly-out submenu vertical nudge (px, <= 0) to keep it on screen.
  const [subShift, setSubShift] = useState(0)
  const pointKey = point ? `${point.x}:${point.y}` : null
  const prevKey = useRef<string | null>(null)

  // Reset submenu + position when the menu is reopened elsewhere, then clamp
  // the menu inside the viewport once it has been measured.
  useLayoutEffect(() => {
    if (prevKey.current !== pointKey) {
      prevKey.current = pointKey
      setOpenSub(null)
      setPos(null)
    }
    if (!point || !ref.current) return
    // offsetWidth/Height ignore the enter animation's scale transform, so the
    // menu is clamped using its final size (no few-px overshoot on phones).
    const w = ref.current.offsetWidth
    const h = ref.current.offsetHeight
    const pad = 8
    const x = Math.min(point.x, window.innerWidth - w - pad)
    const y = Math.min(point.y, window.innerHeight - h - pad)
    const next = { x: Math.max(pad, x), y: Math.max(pad, y) }
    setPos((prev) => (prev && prev.x === next.x && prev.y === next.y ? prev : next))
  // Re-measure after submenu open/close too (inline submenus on phones change
  // the menu height), so the clamped position stays inside the viewport.
  }, [point, pointKey, items.length, openSub])

  // Keep the desktop fly-out submenu inside the viewport: if it would extend
  // below the bottom edge (e.g. the LAN device picker has many entries), shift
  // it up (it also has its own max-height + scroll).
  useLayoutEffect(() => {
    const el = subRef.current
    if (!openSub || !el || window.innerWidth < 768) {
      setSubShift(0)
      return
    }
    el.style.transform = ''
    const rect = el.getBoundingClientRect()
    const pad = 8
    let shift = 0
    if (rect.bottom > window.innerHeight - pad) shift = window.innerHeight - pad - rect.bottom
    if (rect.top + shift < pad) shift += pad - (rect.top + shift)
    setSubShift(shift)
  }, [openSub, pos, items])

  useEffect(() => {
    if (!point) return
    const onDown = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) onClose()
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    const onResize = () => onClose()
    window.addEventListener('mousedown', onDown, true)
    window.addEventListener('keydown', onKey)
    window.addEventListener('resize', onResize)
    window.addEventListener('blur', onClose)
    return () => {
      window.removeEventListener('mousedown', onDown, true)
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('resize', onResize)
      window.removeEventListener('blur', onClose)
    }
  }, [point, onClose])

  if (!point) return null

  return createPortal(
    <AnimatePresence>
      <motion.div
        ref={ref}
        key="ctx-menu"
        initial={{ opacity: 0, scale: 0.94, y: -4 }}
        animate={{ opacity: 1, scale: 1, y: 0 }}
        exit={{ opacity: 0, scale: 0.96 }}
        transition={{ duration: 0.12, ease: 'easeOut' }}
        className="glass-strong fixed z-[1000] max-h-[calc(100dvh-16px)] min-w-[208px] max-w-[calc(100vw-16px)] touch-scroll overflow-y-auto rounded-xl p-1.5 md:overflow-visible"
        style={{
          left: pos?.x ?? point.x,
          top: pos?.y ?? point.y,
          visibility: pos ? 'visible' : 'hidden',
        }}
        onContextMenu={(e) => e.preventDefault()}
        role="menu"
      >
        {title && (
          <div className="mb-1 truncate border-b border-white/8 px-2.5 pt-1 pb-2 text-[11px] font-medium tracking-wide text-slate-400">
            {title}
          </div>
        )}
        {/* Phones have no hover and no reliable right-click: a tap selects. */}
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation()
            onClose()
          }}
          data-testid="ctx-menu-close"
          className="mb-1 flex min-h-9 w-full items-center justify-center gap-1.5 rounded-lg border border-white/8 bg-white/[0.03] text-[11.5px] text-slate-400 active:bg-white/[0.08] md:hidden"
        >
          关闭菜单
        </button>
        {items.map((item) => {
          const Icon = item.icon
          return (
            <div key={item.id} className="relative">
              {item.separatorBefore && <div className="my-1 h-px bg-white/8" />}
              <button
                type="button"
                role="menuitem"
                disabled={item.disabled}
                aria-haspopup={item.children ? 'menu' : undefined}
                aria-expanded={item.children ? openSub === item.id : undefined}
                className={[
                  'flex min-h-10 w-full items-center gap-2.5 rounded-lg px-2.5 py-2 text-left text-[12.5px] transition-colors md:min-h-0',
                  item.disabled
                    ? 'cursor-not-allowed text-slate-600'
                    : item.danger
                      ? 'text-rose-300 hover:bg-rose-500/15 hover:text-rose-200'
                      : 'text-slate-200 hover:bg-cyan-400/12 hover:text-cyan-100',
                ].join(' ')}
                onMouseEnter={() => setOpenSub(item.children ? item.id : null)}
                onClick={(e) => {
                  e.stopPropagation()
                  if (item.children) {
                    // Hover already opens the submenu on pointer devices; a
                    // click keeps it open (never toggles it shut) so touch /
                    // keyboard users can open it too.
                    setOpenSub(item.id)
                    return
                  }
                  onClose()
                  item.onSelect?.()
                }}
              >
                {Icon ? <Icon size={14} className="shrink-0 opacity-80" /> : <span className="w-[14px]" />}
                <span className="flex-1 truncate">{item.label}</span>
                {item.hint && <span className="shrink-0 text-[10.5px] text-slate-500">{item.hint}</span>}
                {item.children && <ChevronRight size={13} className="shrink-0 text-slate-500" />}
              </button>

              {item.children && openSub === item.id && (
                <div
                  ref={subRef}
                  style={window.innerWidth >= 768 && subShift !== 0 ? { transform: `translateY(${subShift}px)` } : undefined}
                  className={[
                    // On desktop the fly-out opens beside the menu with its top
                    // aligned to the item; `subShift` nudges it up when it
                    // would overflow the viewport bottom (many entries, e.g.
                    // the LAN device picker, also scroll internally). Phones
                    // expand inline inside the scrollable menu.
                    'glass-strong relative mt-1 w-full rounded-xl p-1.5 md:absolute md:top-0 md:mt-0 md:max-h-[min(60vh,340px)] md:w-auto md:min-w-[190px] md:overflow-y-auto',
                    pos && pos.x + 420 > window.innerWidth ? 'md:right-full md:mr-1' : 'md:left-full md:ml-1',
                  ].join(' ')}
                  role="menu"
                >
                  {item.children.map((sub) => {
                    const SubIcon = sub.icon
                    return (
                      <button
                        key={sub.id}
                        type="button"
                        role="menuitem"
                        disabled={sub.disabled}
                        className="flex min-h-10 w-full items-center gap-2.5 rounded-lg px-2.5 py-2 text-left text-[12.5px] text-slate-200 transition-colors hover:bg-cyan-400/12 hover:text-cyan-100 disabled:cursor-not-allowed disabled:text-slate-600 md:min-h-0"
                        onClick={(e) => {
                          e.stopPropagation()
                          onClose()
                          sub.onSelect?.()
                        }}
                      >
                        {SubIcon ? <SubIcon size={14} className="shrink-0 opacity-80" /> : null}
                        <span className="flex-1 truncate">{sub.label}</span>
                        {sub.hint && <span className="shrink-0 text-[10px] text-slate-500">{sub.hint}</span>}
                      </button>
                    )
                  })}
                </div>
              )}
            </div>
          )
        })}
      </motion.div>
    </AnimatePresence>,
    document.body,
  )
}
