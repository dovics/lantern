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
  const [pos, setPos] = useState<{ x: number; y: number } | null>(null)
  const [openSub, setOpenSub] = useState<string | null>(null)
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
    const rect = ref.current.getBoundingClientRect()
    const pad = 8
    const x = Math.min(point.x, window.innerWidth - rect.width - pad)
    const y = Math.min(point.y, window.innerHeight - rect.height - pad)
    const next = { x: Math.max(pad, x), y: Math.max(pad, y) }
    setPos((prev) => (prev && prev.x === next.x && prev.y === next.y ? prev : next))
  }, [point, pointKey, items.length])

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
        className="glass-strong fixed z-[1000] min-w-[208px] overflow-visible rounded-xl p-1.5"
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
                  'flex w-full items-center gap-2.5 rounded-lg px-2.5 py-2 text-left text-[12.5px] transition-colors',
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
                  className={[
                    'glass-strong absolute top-0 min-w-[190px] rounded-xl p-1.5',
                    pos && pos.x + 420 > window.innerWidth ? 'right-full mr-1' : 'left-full ml-1',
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
                        className="flex w-full items-center gap-2.5 rounded-lg px-2.5 py-2 text-left text-[12.5px] text-slate-200 transition-colors hover:bg-cyan-400/12 hover:text-cyan-100 disabled:cursor-not-allowed disabled:text-slate-600"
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
