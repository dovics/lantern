import { useEffect } from 'react'
import { motion } from 'framer-motion'
import { History, RefreshCw, X } from 'lucide-react'
import type { Device } from '../api/types'
import { useDeviceEventsQuery } from '../hooks/queries'
import { formatTime, relativeTime } from '../lib/deviceMeta'

interface HistoryDrawerProps {
  device: Device | null
  onClose: () => void
}

/** Slide-over showing a device's online history events from the backend. */
export function HistoryDrawer({ device, onClose }: HistoryDrawerProps) {
  const { data, isLoading, isError } = useDeviceEventsQuery(device?.id ?? null)

  useEffect(() => {
    if (!device) return
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && onClose()
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [device, onClose])

  if (!device) return null

  return (
    <div className="fixed inset-0 z-[800] flex justify-end bg-black/45 backdrop-blur-[2px]" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <motion.aside
        initial={{ x: 32, opacity: 0 }}
        animate={{ x: 0, opacity: 1 }}
        transition={{ duration: 0.2, ease: 'easeOut' }}
        className="glass-strong flex h-full w-full max-w-[400px] flex-col"
      >
        <div className="flex items-center justify-between border-b border-white/8 px-5 py-4">
          <div className="min-w-0">
            <div className="flex items-center gap-2 text-[14px] font-semibold text-slate-100">
              <History size={16} className="text-cyan-300" />
              在线历史
            </div>
            <div className="mt-0.5 truncate font-mono text-[11px] text-slate-500">
              {device.name || device.hostname || device.ip} · {device.mac}
            </div>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg p-1.5 text-slate-400 hover:bg-white/10 hover:text-slate-100"
            aria-label="关闭"
          >
            <X size={16} />
          </button>
        </div>

        <div className="flex-1 overflow-y-auto px-5 py-4">
          <div className="mb-4 grid grid-cols-2 gap-2.5">
            <Stat label="首次发现" value={relativeTime(device.first_seen)} />
            <Stat label="最近在线" value={relativeTime(device.last_seen)} />
            <Stat label="当前状态" value={device.online ? '在线' : '离线'} accent={device.online ? 'text-emerald-300' : 'text-slate-400'} />
            <Stat label="厂商" value={device.vendor || '未知'} />
          </div>

          {isLoading && (
            <div className="flex items-center gap-2 text-[12px] text-slate-500">
              <RefreshCw size={13} className="animate-spin" /> 加载事件…
            </div>
          )}
          {isError && (
            <div className="rounded-xl border border-white/8 bg-white/[0.03] px-4 py-5 text-[12px] leading-relaxed text-slate-500">
              无法读取历史事件（后端不可达或演示设备）。Phase 1 接入探活调度后，这里会记录每次上线 / 下线。
            </div>
          )}
          {!isLoading && !isError && (data?.length ?? 0) === 0 && (
            <div className="rounded-xl border border-white/8 bg-white/[0.03] px-4 py-5 text-[12px] leading-relaxed text-slate-500">
              暂无历史事件。上线 / 下线记录将在 Phase 1 探活接入后写入。
            </div>
          )}
          {!isLoading && !isError && (data?.length ?? 0) > 0 && (
            <ol className="relative ml-2 border-l border-white/10 pl-4">
              {data!.map((ev) => (
                <li key={ev.id} className="relative pb-4 last:pb-0">
                  <span
                    className={[
                      'absolute top-1 -left-[21px] h-2 w-2 rounded-full ring-2 ring-ink-900',
                      ev.kind === 'online' ? 'bg-emerald-400' : ev.kind === 'offline' ? 'bg-slate-500' : 'bg-cyan-400',
                    ].join(' ')}
                  />
                  <div className="text-[12px] text-slate-200">
                    {ev.kind === 'online' ? '上线' : ev.kind === 'offline' ? '离线' : ev.kind}
                    {ev.detail ? <span className="text-slate-500"> · {ev.detail}</span> : null}
                  </div>
                  <div className="font-mono text-[10.5px] text-slate-600">{formatTime(ev.occurred_at)}</div>
                </li>
              ))}
            </ol>
          )}
        </div>
      </motion.aside>
    </div>
  )
}

function Stat({ label, value, accent }: { label: string; value: string; accent?: string }) {
  return (
    <div className="rounded-xl border border-white/8 bg-white/[0.03] px-3 py-2.5">
      <div className="text-[10px] tracking-wider text-slate-500 uppercase">{label}</div>
      <div className={`mt-1 truncate text-[12.5px] font-medium ${accent ?? 'text-slate-200'}`}>{value}</div>
    </div>
  )
}
