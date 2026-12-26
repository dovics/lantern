import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useRef,
  useState,
  type ReactNode,
} from 'react'
import { AnimatePresence, motion } from 'framer-motion'
import { TriangleAlert } from 'lucide-react'

export interface NotificationTarget {
  view: 'topology' | 'devices' | 'services' | 'health' | 'ipv6' | 'security' | 'webhooks' | 'upnp' | 'settings'
  deviceId?: number
  deviceName?: string
}

export interface ConfirmOptions {
  title: string
  message: string
  confirmLabel?: string
  cancelLabel?: string
  danger?: boolean
}

export interface NavApi {
  openDevice: (target: NotificationTarget) => void
  /** Ask the user to confirm a (destructive) action; resolves true when confirmed. */
  confirm: (opts: ConfirmOptions) => Promise<boolean>
}

const NavContext = createContext<NavApi | null>(null)

export function useNav(): NavApi {
  const ctx = useContext(NavContext)
  if (!ctx) throw new Error('useNav must be used inside <NavProvider>')
  return ctx
}

interface PendingConfirm extends ConfirmOptions {
  resolve: (ok: boolean) => void
}

/**
 * Provides cross-component navigation (notification click -> device) and an
 * in-app glass confirm dialog (never window.confirm, which is blocked in
 * some embeddings).
 */
export function NavProvider({
  children,
  onOpenDevice,
}: {
  children: ReactNode
  onOpenDevice: (t: NotificationTarget) => void
}) {
  const [pending, setPending] = useState<PendingConfirm | null>(null)
  const pendingRef = useRef<PendingConfirm | null>(null)
  pendingRef.current = pending

  const confirm = useCallback((opts: ConfirmOptions) => {
    return new Promise<boolean>((resolve) => {
      setPending({ ...opts, resolve })
    })
  }, [])

  const settle = useCallback((ok: boolean) => {
    const p = pendingRef.current
    if (!p) return
    p.resolve(ok)
    setPending(null)
  }, [])

  return (
    <NavContext.Provider value={{ openDevice: onOpenDevice, confirm }}>
      {children}
      <ConfirmDialog pending={pending} onSettle={settle} />
    </NavContext.Provider>
  )
}

function ConfirmEsc({ onCancel }: { onCancel: () => void }) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && onCancel()
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onCancel])
  return null
}

function ConfirmDialog({ pending, onSettle }: { pending: PendingConfirm | null; onSettle: (ok: boolean) => void }) {
  return (
    <AnimatePresence>
      {pending && (
        <motion.div
          key="confirm"
          initial={{ opacity: 0 }}
          animate={{ opacity: 1 }}
          exit={{ opacity: 0 }}
          className="fixed inset-0 z-[950] flex items-center justify-center bg-black/60 p-4 backdrop-blur-sm"
          onMouseDown={(e) => {
            if (e.target === e.currentTarget) onSettle(false)
          }}
          role="dialog"
          aria-modal="true"
          aria-label={pending.title}
        >
          <ConfirmEsc onCancel={() => onSettle(false)} />
          <motion.div
            tabIndex={-1}
            autoFocus
            initial={{ scale: 0.95, y: 8 }}
            animate={{ scale: 1, y: 0 }}
            exit={{ scale: 0.97, y: 4 }}
            className="glass-strong max-h-[calc(100dvh-1rem)] w-full max-w-[min(420px,calc(100vw-1rem))] overflow-y-auto rounded-2xl p-5 outline-none"
          >
            <div className="mb-2 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
              <TriangleAlert size={16} className={pending.danger ? 'text-rose-300' : 'text-amber-300'} />
              {pending.title}
            </div>
            <div className="mb-5 text-[12.5px] leading-relaxed whitespace-pre-wrap text-slate-300">{pending.message}</div>
            <div className="flex justify-end gap-2">
              <button
                type="button"
                onClick={() => onSettle(false)}
                className="rounded-xl px-3.5 py-2 text-[12.5px] text-slate-400 transition-colors hover:bg-white/[0.06] hover:text-slate-200"
              >
                {pending.cancelLabel ?? '取消'}
              </button>
              <button
                type="button"
                onClick={() => onSettle(true)}
                className={[
                  'rounded-xl px-4 py-2 text-[12.5px] font-semibold transition-opacity hover:opacity-90',
                  pending.danger
                    ? 'bg-gradient-to-r from-rose-400 to-red-500 text-slate-950'
                    : 'bg-gradient-to-r from-cyan-400 to-blue-500 text-slate-950',
                ].join(' ')}
              >
                {pending.confirmLabel ?? '确认'}
              </button>
            </div>
          </motion.div>
        </motion.div>
      )}
    </AnimatePresence>
  )
}
