import { useEffect, useRef, useState } from 'react'
import {
  Activity,
  AlertTriangle,
  Boxes,
  Globe,
  Globe2,
  HeartPulse,
  List,
  MoreHorizontal,
  Network,
  Radar,
  Settings,
  ShieldCheck,
  SlidersHorizontal,
  Terminal,
  Waypoints,
  Webhook,
  X,
} from 'lucide-react'
import type { LucideIcon } from 'lucide-react'
import type { ScanStatus, TailscaleSystemStatus } from '../api/types'
import { parseServerTime, relativeFromDate, scanPhaseLabel } from '../lib/deviceMeta'

export type ViewKey =
  | 'topology'
  | 'devices'
  | 'services'
  | 'ssh'
  | 'health'
  | 'ipv6'
  | 'security'
  | 'webhooks'
  | 'upnp'
  | 'settings'

export const VIEWS: { key: ViewKey; label: string; short: string; icon: LucideIcon; hint: string }[] = [
  { key: 'topology', label: '拓扑图', short: '拓扑', icon: Network, hint: '设备地图' },
  { key: 'devices', label: '设备列表', short: '设备', icon: List, hint: '台账' },
  { key: 'services', label: '服务目录', short: '服务', icon: Boxes, hint: '服务入口' },
  { key: 'ssh', label: 'SSH', short: 'SSH', icon: Terminal, hint: '终端与文件' },
  { key: 'health', label: '网络健康', short: '健康', icon: HeartPulse, hint: '延迟/测速' },
  { key: 'ipv6', label: 'IPv6 观测', short: 'IPv6', icon: Globe2, hint: '暴露面' },
  { key: 'security', label: '安全中心', short: '安全', icon: ShieldCheck, hint: 'ARP/暴露' },
  { key: 'webhooks', label: 'Webhook', short: 'Webhook', icon: Webhook, hint: '事件推送' },
  { key: 'upnp', label: 'UPnP 映射', short: 'UPnP', icon: SlidersHorizontal, hint: '端口转发' },
  { key: 'settings', label: '设置', short: '设置', icon: Settings, hint: '配置' },
]

/** Views shown directly in the phone bottom bar; the rest live in the "更多" sheet. */
const MOBILE_PRIMARY: ViewKey[] = ['topology', 'devices', 'services', 'health']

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
    <>
      {/* md..xl icon rail / xl+ full sidebar (unchanged on desktop) */}
      <nav className="glass hidden w-[68px] shrink-0 flex-col items-center gap-1 overflow-y-auto py-3.5 md:flex xl:w-[204px] xl:items-stretch xl:px-3 no-scrollbar">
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

      {/* Phone bottom tab bar (<md) */}
      <MobileTabBar
        active={active}
        onChange={onChange}
        unread={unread}
        running={running}
        scan={scan}
        degraded={degraded}
      />
    </>
  )
}

function MobileTabBar({
  active,
  onChange,
  unread,
  running,
  scan,
  degraded,
}: {
  active: ViewKey
  onChange: (key: ViewKey) => void
  unread: number
  running: boolean
  scan?: ScanStatus
  degraded?: boolean
}) {
  const [moreOpen, setMoreOpen] = useState(false)
  const primary = VIEWS.filter((v) => MOBILE_PRIMARY.includes(v.key))
  const secondary = VIEWS.filter((v) => !MOBILE_PRIMARY.includes(v.key))
  const activeSecondary = secondary.find((v) => v.key === active)
  const sheetRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!moreOpen) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setMoreOpen(false)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [moreOpen])

  // Close the sheet if the viewport grows to desktop size.
  useEffect(() => {
    if (!moreOpen) return
    const mq = window.matchMedia('(min-width: 768px)')
    const onChangeMq = () => mq.matches && setMoreOpen(false)
    mq.addEventListener('change', onChangeMq)
    return () => mq.removeEventListener('change', onChangeMq)
  }, [moreOpen])

  const tabCls = (isActive: boolean) =>
    [
      'relative flex min-h-[52px] flex-1 flex-col items-center justify-center gap-0.5 rounded-xl px-1 py-1.5 text-[10.5px] font-medium transition-colors',
      isActive
        ? 'bg-gradient-to-b from-cyan-400/20 to-blue-500/[0.06] text-cyan-100 ring-1 ring-cyan-300/35'
        : 'text-slate-400 active:bg-white/[0.06]',
    ].join(' ')

  return (
    <>
      <nav
        className="pb-safe glass-strong fixed inset-x-0 bottom-0 z-40 border-x-0 border-b-0 md:hidden"
        aria-label="主导航"
        data-testid="mobile-tabbar"
      >
        <div className="flex items-stretch gap-1 px-2 pt-1.5 pb-1.5">
          {primary.map((v) => {
            const Icon = v.icon
            const isActive = active === v.key
            return (
              <button
                key={v.key}
                type="button"
                onClick={() => {
                  setMoreOpen(false)
                  onChange(v.key)
                }}
                aria-label={v.label}
                aria-current={isActive ? 'page' : undefined}
                data-testid={`mobile-tab-${v.key}`}
                className={tabCls(isActive)}
              >
                <Icon size={19} strokeWidth={isActive ? 2.2 : 1.8} />
                <span className="leading-none whitespace-nowrap">{v.short}</span>
                {v.key === 'topology' && unread > 0 && (
                  <span
                    className="absolute top-1.5 right-[calc(50%-18px)] flex h-4 min-w-4 items-center justify-center rounded-full bg-gradient-to-br from-cyan-400 to-blue-500 px-1 text-[9px] font-bold text-slate-950 shadow-[0_0_10px_rgba(34,211,238,0.7)]"
                    aria-label={`${unread} 条未读通知`}
                    data-testid="mobile-tab-unread"
                  >
                    {unread > 99 ? '99+' : unread}
                  </span>
                )}
              </button>
            )
          })}
          {/* "More" opens a sheet with the remaining views (IPv6 / 安全 / Webhook / UPnP / 设置) */}
          <button
            type="button"
            onClick={() => setMoreOpen((v) => !v)}
            aria-label={activeSecondary ? `更多（当前：${activeSecondary.label}）` : '更多'}
            aria-expanded={moreOpen}
            data-testid="mobile-tab-more"
            className={tabCls(Boolean(activeSecondary) || moreOpen)}
          >
            {activeSecondary ? (
              <activeSecondary.icon size={19} strokeWidth={2.2} />
            ) : (
              <MoreHorizontal size={19} strokeWidth={2} />
            )}
            <span className="leading-none whitespace-nowrap">{activeSecondary ? activeSecondary.short : '更多'}</span>
            {activeSecondary && (
              <span className="absolute top-1.5 right-[calc(50%-20px)] h-1.5 w-1.5 rounded-full bg-cyan-300 shadow-[0_0_8px_rgba(34,211,238,0.9)]" />
            )}
          </button>
        </div>
      </nav>

      {moreOpen && (
        <div
          className="fixed inset-0 z-[45] flex items-end justify-center bg-black/50 backdrop-blur-[2px] md:hidden"
          onMouseDown={(e) => {
            if (e.target === e.currentTarget) setMoreOpen(false)
          }}
          role="dialog"
          aria-modal="true"
          aria-label="更多页面"
          data-testid="mobile-more-sheet"
        >
          <div
            ref={sheetRef}
            className="pb-safe glass-strong mb-[calc(62px+env(safe-area-inset-bottom))] max-h-[calc(100dvh-80px-env(safe-area-inset-bottom))] w-[calc(100%-1rem)] max-w-[440px] overflow-y-auto rounded-2xl p-3 shadow-[0_24px_60px_-16px_rgba(0,0,0,0.9)]"
          >
            <div className="mb-2 flex items-center justify-between px-1">
              <div className="flex items-center gap-2 text-[13px] font-semibold text-slate-100">
                <MoreHorizontal size={15} className="text-cyan-300" /> 更多页面
              </div>
              <div className="flex items-center gap-2">
                {(running || degraded) && (
                  <span
                    className={[
                      'flex items-center gap-1 rounded-full px-2 py-0.5 text-[10px]',
                      degraded
                        ? 'bg-amber-400/15 text-amber-200'
                        : 'bg-cyan-400/15 text-cyan-200',
                    ].join(' ')}
                  >
                    {running ? (
                      <>
                        <Radar size={10} className="animate-spin [animation-duration:2.6s]" /> 扫描中
                      </>
                    ) : (
                      <>
                        <AlertTriangle size={10} /> 能力降级
                      </>
                    )}
                  </span>
                )}
                <button
                  type="button"
                  onClick={() => setMoreOpen(false)}
                  aria-label="关闭更多页面"
                  data-testid="mobile-more-close"
                  className="flex h-8 w-8 items-center justify-center rounded-full text-slate-400 active:bg-white/10"
                >
                  <X size={15} />
                </button>
              </div>
            </div>
            <div className="grid grid-cols-3 gap-2">
              {secondary.map((v) => {
                const Icon = v.icon
                const isActive = active === v.key
                return (
                  <button
                    key={v.key}
                    type="button"
                    onClick={() => {
                      setMoreOpen(false)
                      onChange(v.key)
                    }}
                    data-testid={`mobile-more-${v.key}`}
                    aria-current={isActive ? 'page' : undefined}
                    className={[
                      'flex min-h-[76px] flex-col items-center justify-center gap-1.5 rounded-xl border px-2 py-3 text-[12px] font-medium transition-colors',
                      isActive
                        ? 'border-cyan-300/40 bg-cyan-400/15 text-cyan-100'
                        : 'border-white/8 bg-white/[0.03] text-slate-300 active:bg-white/[0.08]',
                    ].join(' ')}
                  >
                    <Icon size={20} strokeWidth={isActive ? 2.2 : 1.8} />
                    <span className="leading-none">{v.label}</span>
                    <span className="text-[10px] leading-none text-slate-500">{v.hint}</span>
                  </button>
                )
              })}
            </div>
            {scan?.last_scan_at && (
              <div className="mt-2.5 border-t border-white/6 px-1 pt-2 text-[10.5px] text-slate-500">
                上次扫描 {relativeFromDate(parseServerTime(scan.last_scan_at))} · 发现 {scan.last_found}
                {scan.last_new > 0 ? ` · 新 ${scan.last_new}` : ''}
              </div>
            )}
          </div>
        </div>
      )}
    </>
  )
}
