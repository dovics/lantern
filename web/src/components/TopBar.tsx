import { useEffect, useState, type ReactNode } from 'react'
import { Command, Monitor } from 'lucide-react'

export interface TopBarProps {
  onlineCount: number
  totalCount: number
  sseStatus: 'connecting' | 'open' | 'closed'
  onOpenCommand?: () => void
  /** Slot rendered on the right (e.g. the notification bell). */
  actions?: ReactNode
}

export function TopBar({ onlineCount, totalCount, sseStatus, onOpenCommand, actions }: TopBarProps) {
  const [now, setNow] = useState(() => new Date())
  const [publicIp] = useState<string>('—')

  useEffect(() => {
    const t = window.setInterval(() => setNow(new Date()), 30_000)
    return () => window.clearInterval(t)
  }, [])

  const sseLabel = sseStatus === 'open' ? '实时连接' : sseStatus === 'connecting' ? '连接中' : '已断开'
  const sseColor =
    sseStatus === 'open'
      ? 'bg-emerald-400 shadow-[0_0_8px_rgba(52,211,153,0.9)]'
      : sseStatus === 'connecting'
        ? 'bg-amber-400 animate-pulse'
        : 'bg-rose-500'

  return (
    <header className="glass relative z-20 flex h-14 shrink-0 items-center gap-4 rounded-2xl px-4">
      {/* Brand */}
      <div className="flex items-center gap-2.5">
        <div className="relative flex h-8 w-8 items-center justify-center rounded-xl bg-gradient-to-br from-cyan-400/25 to-blue-600/25 ring-1 ring-cyan-300/40">
          <span className="absolute inset-0 rounded-xl bg-cyan-400/10 blur-md" />
          <svg viewBox="0 0 24 24" className="relative h-[18px] w-[18px]" fill="none">
            <circle cx="12" cy="11" r="6.5" stroke="#67e8f9" strokeWidth="1.6" />
            <path d="M12 4.5v13M5.5 11h13" stroke="#a5f3fc" strokeWidth="1.3" strokeLinecap="round" opacity="0.8" />
            <circle cx="12" cy="11" r="2" fill="#e0f2fe" />
            <rect x="8.5" y="19" width="7" height="2" rx="1" fill="#38bdf8" />
          </svg>
        </div>
        <div className="leading-none">
          <div className="glow-text text-[15px] font-bold tracking-tight text-slate-50">
            LAN<span className="text-cyan-300">tern</span>
          </div>
          <div className="mt-1 text-[9.5px] font-medium tracking-[0.18em] text-slate-500 uppercase">LAN Awareness</div>
        </div>
      </div>

      <div className="mx-1 hidden h-6 w-px bg-white/10 sm:block" />

      {/* LAN summary */}
      <div className="hidden items-center gap-2 text-[12px] text-slate-300 sm:flex">
        <Monitor size={14} className="text-slate-500" />
        <span>
          <span className="font-semibold text-slate-100">{onlineCount}</span>
          <span className="text-slate-500"> / {totalCount} 台在线</span>
        </span>
      </div>

      <div className="flex-1" />

      {/* Public IP placeholder */}
      <div className="hidden items-center gap-2 rounded-xl border border-white/8 bg-white/[0.03] px-3 py-1.5 md:flex">
        <span className="text-[10px] font-medium tracking-wider text-slate-500 uppercase">公网 IP</span>
        <span className="font-mono text-[12px] text-slate-300">{publicIp}</span>
        <span className="rounded bg-white/5 px-1.5 py-px text-[9.5px] text-slate-500">占位</span>
      </div>

      {/* SSE status */}
      <div
        className="flex items-center gap-1.5 rounded-xl border border-white/8 bg-white/[0.03] px-2.5 py-1.5 text-[11px] text-slate-400"
        title={`SSE 事件流：${sseLabel}`}
      >
        <span className={`h-1.5 w-1.5 rounded-full ${sseColor}`} />
        <span>{sseLabel}</span>
      </div>

      {/* Clock */}
      <div className="hidden font-mono text-[11.5px] text-slate-500 lg:block">
        {now.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false })}
      </div>

      {actions}

      {onOpenCommand && (
        <button
          type="button"
          onClick={onOpenCommand}
          className="hidden items-center gap-1.5 rounded-xl border border-white/8 bg-white/[0.03] px-2.5 py-1.5 text-[11px] text-slate-400 transition-colors hover:border-cyan-300/30 hover:text-cyan-200 xl:flex"
          title="快捷操作"
        >
          <Command size={12} />
          <span>操作</span>
        </button>
      )}
    </header>
  )
}
