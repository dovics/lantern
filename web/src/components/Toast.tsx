import { createContext, useCallback, useContext, useMemo, useRef, useState, type ReactNode } from 'react'
import { AnimatePresence, motion } from 'framer-motion'
import { CheckCircle2, Info, TriangleAlert, X } from 'lucide-react'

export type ToastKind = 'info' | 'success' | 'warn'

interface ToastItem {
  id: number
  kind: ToastKind
  message: string
}

interface ToastApi {
  push: (message: string, kind?: ToastKind) => void
}

const ToastContext = createContext<ToastApi | null>(null)

export function useToast(): ToastApi {
  const ctx = useContext(ToastContext)
  if (!ctx) throw new Error('useToast must be used inside <ToastProvider>')
  return ctx
}

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([])
  const seq = useRef(0)

  const dismiss = useCallback((id: number) => {
    setItems((prev) => prev.filter((t) => t.id !== id))
  }, [])

  const push = useCallback(
    (message: string, kind: ToastKind = 'info') => {
      const id = ++seq.current
      setItems((prev) => [...prev.slice(-3), { id, kind, message }])
      window.setTimeout(() => dismiss(id), 3600)
    },
    [dismiss],
  )

  const api = useMemo(() => ({ push }), [push])

  return (
    <ToastContext.Provider value={api}>
      {children}
      <div className="pointer-events-none fixed bottom-[calc(76px+env(safe-area-inset-bottom))] left-1/2 z-[1100] flex w-[calc(100vw-1rem)] -translate-x-1/2 flex-col items-center gap-2 md:bottom-5 md:w-auto">
        <AnimatePresence>
          {items.map((t) => {
            const Icon = t.kind === 'success' ? CheckCircle2 : t.kind === 'warn' ? TriangleAlert : Info
            const tone =
              t.kind === 'success'
                ? 'text-emerald-300'
                : t.kind === 'warn'
                  ? 'text-amber-300'
                  : 'text-cyan-300'
            return (
              <motion.div
                key={t.id}
                layout
                initial={{ opacity: 0, y: 14, scale: 0.96 }}
                animate={{ opacity: 1, y: 0, scale: 1 }}
                exit={{ opacity: 0, y: 8, scale: 0.97 }}
                transition={{ duration: 0.18, ease: 'easeOut' }}
                className="glass-strong pointer-events-auto flex max-w-[min(92vw,520px)] items-center gap-2.5 rounded-xl px-3.5 py-2.5 text-[12.5px] text-slate-100"
              >
                <Icon size={15} className={`shrink-0 ${tone}`} />
                <span className="leading-snug">{t.message}</span>
                <button
                  type="button"
                  className="ml-1 rounded p-0.5 text-slate-500 hover:bg-white/10 hover:text-slate-200"
                  onClick={() => dismiss(t.id)}
                  aria-label="关闭提示"
                >
                  <X size={13} />
                </button>
              </motion.div>
            )
          })}
        </AnimatePresence>
      </div>
    </ToastContext.Provider>
  )
}
