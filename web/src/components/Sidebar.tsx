import {
  Activity,
  AlertTriangle,
  Boxes,
  Globe,
  Globe2,
  HeartPulse,
  List,
  Network,
  Radar,
  Settings,
  ShieldCheck,
  SlidersHorizontal,
  Waypoints,
  Webhook,
} from 'lucide-react'
import type { LucideIcon } from 'lucide-react'
import type { ScanStatus, TailscaleSystemStatus } from '../api/types'
import { parseServerTime, relativeFromDate, scanPhaseLabel } from '../lib/deviceMeta'

export type ViewKey =
  | 'topology'
  | 'devices'
  | 'services'
  | 'health'
  | 'ipv6'
  | 'security'
  | 'webhooks'
  | 'upnp'
  | 'settings'

export const VIEWS: { key: ViewKey; label: string; icon: LucideIcon; hint: string }[] = [
  { key: 'topology', label: '拓扑图', icon: Network, hint: '设备地图' },
  { key: 'devices', label: '设备列表', icon: List, hint: '台账' },
  { key: 'services', label: '服务目录', icon: Boxes, hint: '服务入口' },
  { key: 'health', label: '网络健康', icon: HeartPulse, hint: '延迟/测速' },
  { key: 'ipv6', label: 'IPv6 观测', icon: Globe2, hint: '暴露面' },
  { key: 'security', label: '安全中心', icon: ShieldCheck, hint: 'ARP/暴露' },
  { key: 'webhooks', label: 'Webhook', icon: Webhook, hint: '事件推送' },
  { key: 'upnp', label: 'UPnP 映射', icon: SlidersHorizontal, hint: '端口转发' },
  { key: 'settings', label: '设置', icon: Settings, hint: '配置' },
]

interface SidebarProps {
  active: ViewKey
  onChange: (key: ViewKey) => void
  deviceCount: number
  unread: number
  scan?: ScanStatus
  degraded?: boolean
  publicIp?: string
  /** /api/system tailscale summary (optional). */
  tailscale?: TailscaleSystemStatus
}

export function Sidebar({ active, onChange, deviceCount, unread, scan, degraded, publicIp, tailscale }: SidebarProps) {
  const running = scan?.running ?? false
  const lastDate = parseServerTime(scan?.last_scan_at)

  return (
    <nav className="glass flex w-[68px] shrink-0 flex-col items-center gap-1 rounded-2xl py-3.5 xl:w-[204px] xl:items-stretch xl:px-3">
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
            aria-label={v.label}
            aria-current={isActive ? 'page' : undefined}
            className={[
              'group relative flex items-center gap-3 rounded-xl px-3 py-2 transition-all',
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
            <span className="hidden text-[10px] text-slate-600 2xl:block">{v.hint}</span>
          </button>
        )
      })}

      <div className="flex-1" />

      {/* Compact live status card */}
      <div className="hidden w-full flex-col gap-1.5 rounded-xl border border-white/6 bg-white/[0.02] px-3 py-2.5 text-[10.5px] leading-relaxed text-slate-500 xl:flex">
        <div className="flex items-center gap-1.5 text-slate-300">
          {running ? (
            <Radar size={12} className="animate-spin text-cyan-300 [animation-duration:2.6s]" />
          ) : (
            <Activity size={12} className="text-slate-400" />
          )}
          {running ? (
            <span className="truncate text-cyan-200">扫描中 · {scanPhaseLabel(scan?.phase)}</span>
          ) : lastDate ? (
            <span className="truncate">上次扫描 {relativeFromDate(lastDate)}</span>
          ) : (
            <span className="truncate">等待首轮扫描</span>
          )}
        </div>
        {!running && scan?.last_scan_at && (
          <div className="flex items-center justify-between text-[10px] text-slate-600">
            <span>发现 {scan.last_found}</span>
            {scan.last_new > 0 && <span className="text-emerald-300/80">新 {scan.last_new}</span>}
            <span>
              {scan.scan_interval_sec
                ? `定时 ${scan.scan_interval_sec >= 3600 ? `${Math.round(scan.scan_interval_sec / 3600)}h` : `${Math.round(scan.scan_interval_sec / 60)}m`}`
                : `探活 ${scan.probe_interval_sec}s`}
            </span>
          </div>
        )}
        {degraded && (
          <div className="flex items-center gap-1 rounded-lg border border-amber-300/25 bg-amber-400/10 px-2 py-1 text-amber-200">
            <AlertTriangle size={11} className="shrink-0" />
            <span className="truncate">能力降级</span>
          </div>
        )}
        <div className="flex items-center gap-1.5 text-[10px] text-slate-500">
          <Globe size={11} className="shrink-0" />
          <span className="truncate font-mono">{publicIp || '公网 IP 未知'}</span>
        </div>
        {tailscale && (
          <div
            className="flex items-center gap-1.5 text-[10px] text-slate-500"
            title={
              tailscale.available !== false
                ? `Tailscale${tailscale.tailnet ? ` · ${tailscale.tailnet}` : ''}${tailscale.self_ip ? ` · 本机 ${tailscale.self_ip}` : ''}`
                : `Tailscale 不可用${tailscale.reason ? `：${tailscale.reason}` : ''}`
            }
            data-testid="sidebar-tailscale"
          >
            <Waypoints size={11} className={`shrink-0 ${tailscale.available !== false ? 'text-teal-300/80' : 'text-slate-500'}`} />
            {tailscale.available !== false ? (
              <span className="truncate text-teal-200/70">
                Tailscale {tailscale.peer_count ?? 0} 节点
                {tailscale.online_count != null ? ` · ${tailscale.online_count} 在线` : ''}
              </span>
            ) : (
              <span className="truncate">Tailscale 不可用</span>
            )}
          </div>
        )}
      </div>

      <div className="rounded-xl border border-white/6 bg-white/[0.02] px-2.5 py-2 text-[10px] leading-relaxed text-slate-500 xl:hidden" title="LANtern Phase 1">
        <Network size={12} />
      </div>
    </nav>
  )
}
