import { List, Map as MapIcon, Network, Settings, SlidersHorizontal } from 'lucide-react'
import type { LucideIcon } from 'lucide-react'

export type ViewKey = 'topology' | 'devices' | 'upnp' | 'settings'

export const VIEWS: { key: ViewKey; label: string; icon: LucideIcon; hint: string }[] = [
  { key: 'topology', label: '拓扑图', icon: Network, hint: '设备地图' },
  { key: 'devices', label: '设备列表', icon: List, hint: '台账' },
  { key: 'upnp', label: 'UPnP 映射', icon: SlidersHorizontal, hint: '端口转发' },
  { key: 'settings', label: '设置', icon: Settings, hint: '配置' },
]

interface SidebarProps {
  active: ViewKey
  onChange: (key: ViewKey) => void
  deviceCount: number
  unread: number
}

export function Sidebar({ active, onChange, deviceCount, unread }: SidebarProps) {
  return (
    <nav className="glass flex w-[68px] shrink-0 flex-col items-center gap-1.5 rounded-2xl py-4 xl:w-[188px] xl:items-stretch xl:px-3">
      <div className="mb-2 hidden px-2 text-[10px] font-semibold tracking-[0.2em] text-slate-500 uppercase xl:block">
        导航
      </div>
      {VIEWS.map((v) => {
        const Icon = v.icon
        const isActive = active === v.key
        return (
          <button
            key={v.key}
            type="button"
            onClick={() => onChange(v.key)}
            title={v.label}
            className={[
              'group relative flex items-center gap-3 rounded-xl px-3 py-2.5 transition-all',
              'justify-center xl:justify-start',
              isActive
                ? 'bg-gradient-to-r from-cyan-400/18 to-blue-500/8 text-cyan-100 ring-1 ring-cyan-300/35'
                : 'text-slate-400 hover:bg-white/[0.05] hover:text-slate-100',
            ].join(' ')}
          >
            {isActive && (
              <span className="absolute top-1/2 left-0 h-5 w-[3px] -translate-y-1/2 rounded-r-full bg-cyan-300 shadow-[0_0_10px_rgba(34,211,238,0.9)]" />
            )}
            <Icon size={17} strokeWidth={isActive ? 2.1 : 1.7} className="shrink-0" />
            <span className="hidden min-w-0 flex-1 truncate text-[12.5px] font-medium xl:block">{v.label}</span>
            {v.key === 'devices' && deviceCount > 0 && (
              <span className="hidden rounded bg-white/8 px-1.5 py-px font-mono text-[10px] text-slate-400 xl:block">
                {deviceCount}
              </span>
            )}
            {v.key === 'topology' && unread > 0 && (
              <span className="absolute top-1 right-1 hidden h-1.5 w-1.5 rounded-full bg-cyan-300 xl:block" />
            )}
            <span className="hidden text-[10px] text-slate-600 xl:block">{v.hint}</span>
          </button>
        )
      })}

      <div className="flex-1" />

      <div className="hidden rounded-xl border border-white/6 bg-white/[0.02] px-3 py-2.5 text-[10.5px] leading-relaxed text-slate-500 xl:block">
        <div className="mb-1 flex items-center gap-1.5 text-slate-400">
          <MapIcon size={12} />
          <span>Phase 1 骨架</span>
        </div>
        发现 / 探活 / UPnP 将在后续接入。
      </div>
    </nav>
  )
}
