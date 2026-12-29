import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Command, Globe, Monitor, RefreshCw, Radar, ShieldAlert, ShieldCheck, Waypoints, X } from 'lucide-react'
import type { ScanStatus, SystemSecuritySummary, TailscaleCapability, TailscaleSystemStatus } from '../api/types'
import { SECURITY_RISK_META, securityRiskMeta } from '../lib/p3Meta'
import {
  formatDuration,
  parseServerTime,
  relativeFromDate,
  SCAN_PHASE_ORDER,
  scanPhaseLabel,
} from '../lib/deviceMeta'

export interface TopBarProps {
  onlineCount: number
  totalCount: number
  sseStatus: 'connecting' | 'open' | 'closed'
  onOpenCommand?: () => void
  /** Slot rendered on the right (e.g. the notification bell). */
  actions?: ReactNode
  publicIp?: string
  publicIpSince?: number
  publicIpFlash?: boolean
  degraded?: boolean
  scan?: ScanStatus
  scanRunning?: boolean
  scanPhase?: string
  scanBusy?: boolean
  onRefreshScan?: () => void
  /** /api/system tailscale summary (may be missing on older backends). */
  tailscale?: TailscaleSystemStatus
  /** capabilities.tailscale fallback when /api/system.tailscale is absent. */
  tailscaleCap?: TailscaleCapability
  /** /api/system.security summary (Phase 3; omitted on older backends). */
  security?: SystemSecuritySummary
  /** Sign out (clears the session cookie). Shown inside the phone status panel. */
  onLogout?: () => void
}

const SCAN_PHASES = SCAN_PHASE_ORDER

export function TopBar({
  onlineCount,
  totalCount,
  sseStatus,
  onOpenCommand,
  actions,
  publicIp,
  publicIpSince,
  publicIpFlash,
  degraded,
  scan,
  scanRunning,
  scanPhase,
  scanBusy,
  onRefreshScan,
  tailscale,
  tailscaleCap,
  security,
  onLogout,
}: TopBarProps) {
  const [now, setNow] = useState(() => new Date())
  const [panelOpen, setPanelOpen] = useState(false)
  const panelWrapRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const t = window.setInterval(() => setNow(new Date()), 30_000)
    return () => window.clearInterval(t)
  }, [])
  void now

  // Close the mobile status panel on outside tap / Escape / resize to desktop.
  useEffect(() => {
    if (!panelOpen) return
    const onDown = (e: MouseEvent | TouchEvent) => {
      if (panelWrapRef.current && !panelWrapRef.current.contains(e.target as Node)) setPanelOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setPanelOpen(false)
    }
    window.addEventListener('mousedown', onDown, true)
    window.addEventListener('touchstart', onDown, true)
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('mousedown', onDown, true)
      window.removeEventListener('touchstart', onDown, true)
      window.removeEventListener('keydown', onKey)
    }
  }, [panelOpen])

  const sseLabel = sseStatus === 'open' ? '实时连接' : sseStatus === 'connecting' ? '连接中' : '已断开'
  const sseColor =
    sseStatus === 'open'
      ? 'bg-emerald-400 shadow-[0_0_8px_rgba(52,211,153,0.9)]'
      : sseStatus === 'connecting'
        ? 'bg-amber-400 animate-pulse'
        : 'bg-rose-500'

  const running = scanRunning ?? scan?.running ?? false
  const phase = scanPhase ?? scan?.phase
  const phaseIndex = (SCAN_PHASES as readonly string[]).indexOf(phase ?? '')
  const lastScanDate = parseServerTime(scan?.last_scan_at)

  return (
    <header className="glass relative z-30 flex min-h-14 shrink-0 flex-wrap items-center gap-x-2 gap-y-1 rounded-2xl px-2.5 py-1.5 sm:flex-nowrap sm:gap-3 sm:px-3.5 sm:py-0">
      {/* Brand */}
      <div className="flex min-w-0 shrink items-center gap-1.5 sm:gap-2.5">
        <div className="relative flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-gradient-to-br from-cyan-400/25 to-blue-600/25 ring-1 ring-cyan-300/40">
          <span className="absolute inset-0 rounded-xl bg-cyan-400/10 blur-md" />
          <svg viewBox="0 0 24 24" className="relative h-[18px] w-[18px]" fill="none">
            <circle cx="12" cy="11" r="6.5" stroke="#67e8f9" strokeWidth="1.6" />
            <path d="M12 4.5v13M5.5 11h13" stroke="#a5f3fc" strokeWidth="1.3" strokeLinecap="round" opacity="0.8" />
            <circle cx="12" cy="11" r="2" fill="#e0f2fe" />
            <rect x="8.5" y="19" width="7" height="2" rx="1" fill="#38bdf8" />
          </svg>
        </div>
        <div className="min-w-0 leading-none">
          <div className="glow-text truncate text-[14px] font-bold tracking-tight text-slate-50 sm:text-[15px]">
            LAN<span className="text-cyan-300">tern</span>
          </div>
          <div className="mt-1 hidden text-[9.5px] font-medium tracking-[0.18em] text-slate-500 uppercase sm:block">
            LAN Awareness
          </div>
        </div>
      </div>

      <div className="mx-0.5 hidden h-6 w-px bg-white/10 sm:block" />

      {/* LAN summary — compact online chip on phones, full text on sm+ */}
      <div className="flex shrink-0 items-center gap-1.5 text-[12px] text-slate-300 sm:gap-2" data-testid="topbar-online">
        <Monitor size={14} className="shrink-0 text-slate-500" />
        <span className="whitespace-nowrap">
          <span className="font-semibold text-slate-100">{onlineCount}</span>
          <span className="text-slate-500">/{totalCount}</span>
          <span className="hidden text-slate-500 sm:inline"> 台在线</span>
        </span>
      </div>

      {/* Tailscale summary (optional enhancement; not a degraded warning) */}
      <TailscaleSummary tailscale={tailscale} cap={tailscaleCap} />

      {/* Security summary badge (Phase 3; optional) */}
      {security && <SecurityBadge security={security} />}

      {/* Degraded badge */}
      {degraded && (
        <span
          className="hidden items-center gap-1 rounded-lg border border-amber-300/35 bg-amber-400/15 px-2 py-1 text-[10.5px] font-medium text-amber-200 md:inline-flex"
          title="能力降级：主动 ARP/ICMP 不可用，详见顶部告警条"
        >
          <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-amber-300" />
          降级运行
        </span>
      )}

      <div className="flex-1" />

      {/* Scan status + refresh */}
      <div className="hidden shrink-0 items-center gap-1.5 xl:flex">
        <div
          className="flex items-center gap-2 rounded-xl border border-white/8 bg-white/[0.03] px-2.5 py-1.5 text-[11px] text-slate-300"
          title={
            scan
              ? [
                  running ? `扫描中：${scanPhaseLabel(phase)}` : '空闲',
                  scan.last_error ? `上次错误：${scan.last_error}` : '',
                  scan.next_probe_at ? `下次探活：${parseServerTime(scan.next_probe_at)?.toLocaleTimeString('zh-CN') ?? '—'}` : '',
                  scan.probe_interval_sec ? `探活间隔：${scan.probe_interval_sec}s` : '',
                ]
                  .filter(Boolean)
                  .join('\n')
              : '扫描状态不可用'
          }
          aria-live="polite"
        >
          {running ? (
            <>
              <Radar size={13} className="animate-spin text-cyan-300 [animation-duration:2.6s]" />
              <span className="whitespace-nowrap text-cyan-100">扫描中 · {scanPhaseLabel(phase)}</span>
              <span className="flex items-center gap-0.5" aria-hidden>
                {SCAN_PHASES.map((p, i) => (
                  <span
                    key={p}
                    className={`h-1 w-3.5 rounded-full ${i <= phaseIndex ? 'bg-cyan-300' : 'bg-white/10'}`}
                  />
                ))}
              </span>
            </>
          ) : (
            <>
              <Radar size={13} className="text-slate-500" />
              {scan?.last_scan_at ? (
                <span className="whitespace-nowrap text-slate-400">
                  上次扫描 {relativeFromDate(lastScanDate)} · 发现 <span className="text-slate-200">{scan.last_found}</span>
                  {scan.last_new > 0 ? ` · 新 ${scan.last_new}` : ''} · {formatDuration((scan.last_duration_ms ?? 0) / 1000)}
                </span>
              ) : (
                <span className="whitespace-nowrap text-slate-500">尚未扫描</span>
              )}
            </>
          )}
        </div>
        {onRefreshScan && (
          <button
            type="button"
            onClick={onRefreshScan}
            disabled={scanBusy || running}
            aria-label="刷新扫描"
            title={running ? '扫描正在进行中' : '触发手动扫描（ARP + mDNS + SSDP + Tailscale + 设备识别）'}
            className="flex h-[31px] shrink-0 flex-row items-center gap-1 rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-1.5 text-[11px] text-slate-300 transition-colors hover:border-cyan-300/35 hover:text-cyan-200 disabled:cursor-not-allowed disabled:opacity-45"
          >
            <RefreshCw size={12} className={running || scanBusy ? 'animate-spin' : ''} />
            <span className="hidden xl:inline">刷新扫描</span>
          </button>
        )}
      </div>

      {/* Public IP */}
      <div
        className={[
          'hidden items-center gap-2 rounded-xl border px-3 py-1.5 transition-colors xl:flex',
          publicIpFlash
            ? 'border-amber-300/50 bg-amber-400/15'
            : 'border-white/8 bg-white/[0.03]',
        ].join(' ')}
        title={
          publicIp
            ? `公网 IP${publicIpSince ? ` · 自 ${new Date(publicIpSince * 1000).toLocaleString('zh-CN')}` : ''}`
            : '公网 IP 由 UPnP 模块提供，当前未知'
        }
      >
        <Globe size={13} className={publicIp ? 'text-cyan-300' : 'text-slate-500'} />
        <span className="text-[10px] font-medium tracking-wider text-slate-500 uppercase">公网 IP</span>
        <span className={`font-mono text-[12px] ${publicIp ? 'text-slate-200' : 'text-slate-500'}`}>
          {publicIp || '未知'}
        </span>
        {publicIp && publicIpSince ? (
          <span className="whitespace-nowrap text-[10px] text-slate-500">
            {relativeFromDate(new Date(publicIpSince * 1000))}变更
          </span>
        ) : null}
        {!publicIp && (
          <span className="rounded bg-white/5 px-1.5 py-px text-[9.5px] text-slate-500">UPnP 未就绪</span>
        )}
      </div>

      {/* SSE status (hidden below sm; shown in the mobile "more" panel) */}
      <div
        className="hidden items-center gap-1.5 rounded-xl border border-white/8 bg-white/[0.03] px-2.5 py-1.5 text-[11px] text-slate-400 lg:flex"
        title={`SSE 事件流：${sseLabel}`}
      >
        <span className={`h-1.5 w-1.5 rounded-full ${sseColor}`} />
        <span>{sseLabel}</span>
      </div>

      {/* Clock */}
      <div className="hidden font-mono text-[11.5px] text-slate-500 xl:block">
        {now.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false })}
      </div>

      {actions}

      {/* Phone status trigger: everything hidden from the compact top bar
          (public IP, SSE, scan, Tailscale, security) lives in this sheet. */}
      <div className="relative md:hidden" ref={panelWrapRef}>
        <button
          type="button"
          onClick={() => setPanelOpen((v) => !v)}
          aria-label="更多状态信息"
          aria-expanded={panelOpen}
          data-testid="topbar-more"
          className={[
            'relative flex h-10 w-10 items-center justify-center rounded-xl border transition-colors',
            panelOpen
              ? 'border-cyan-300/45 bg-cyan-400/15 text-cyan-100'
              : 'border-white/10 bg-white/[0.04] text-slate-300 active:bg-white/[0.08]',
          ].join(' ')}
        >
          {running ? (
            <Radar size={17} className="animate-spin text-cyan-300 [animation-duration:2.6s]" />
          ) : (
            <Waypoints size={17} className={sseStatus === 'open' ? 'text-emerald-300' : sseStatus === 'closed' ? 'text-rose-300' : 'text-amber-300'} />
          )}
          {(running || degraded || (security?.unacked_high ?? 0) > 0 || publicIpFlash) && (
            <span className="absolute top-1.5 right-1.5 h-2 w-2 rounded-full bg-amber-300 shadow-[0_0_8px_rgba(252,211,77,0.9)]" />
          )}
        </button>

        {panelOpen && (
          <div
            className="glass-strong absolute right-0 z-50 mt-2 w-[min(calc(100vw-1rem),340px)] overflow-y-auto rounded-2xl p-3 text-[12px] shadow-[0_20px_60px_-20px_rgba(0,0,0,0.9)]"
            style={{ maxHeight: 'min(70vh, 480px)' }}
            role="dialog"
            aria-label="状态信息"
            data-testid="topbar-more-panel"
          >
            <div className="mb-2 flex items-center gap-1.5">
              <span className="mr-auto text-[13px] font-semibold text-slate-100">运行状态</span>
              <button
                type="button"
                onClick={() => {
                  setPanelOpen(false)
                  onLogout?.()
                }}
                data-testid="topbar-more-logout"
                className="flex h-8 shrink-0 items-center gap-1 rounded-lg border border-white/10 bg-white/[0.04] px-2.5 text-[11.5px] text-slate-300 active:bg-white/[0.08]"
              >
                登出
              </button>
              <button
                type="button"
                onClick={() => setPanelOpen(false)}
                aria-label="关闭状态信息"
                className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full text-slate-400 active:bg-white/10"
              >
                <X size={14} />
              </button>
            </div>
            <div className="flex flex-col gap-1.5">
              {/* Public IP */}
              <div
                className={[
                  'flex flex-wrap items-center gap-x-2 gap-y-1 rounded-xl border px-2.5 py-2',
                  publicIpFlash ? 'border-amber-300/50 bg-amber-400/15' : 'border-white/8 bg-white/[0.03]',
                ].join(' ')}
                data-testid="topbar-more-ip"
              >
                <Globe size={13} className={publicIp ? 'text-cyan-300' : 'text-slate-500'} />
                <span className="text-[10px] font-medium tracking-wider text-slate-500 uppercase">公网 IP</span>
                <span className={`font-mono text-[12px] ${publicIp ? 'text-slate-200' : 'text-slate-500'}`}>
                  {publicIp || '未知'}
                </span>
                {publicIp && publicIpSince ? (
                  <span className="text-[10px] text-slate-500">{relativeFromDate(new Date(publicIpSince * 1000))}变更</span>
                ) : null}
                {!publicIp && (
                  <span className="rounded bg-white/5 px-1.5 py-px text-[9.5px] text-slate-500">UPnP 未就绪</span>
                )}
              </div>

              {/* SSE */}
              <div className="flex items-center gap-2 rounded-xl border border-white/8 bg-white/[0.03] px-2.5 py-2">
                <span className={`h-1.5 w-1.5 rounded-full ${sseColor}`} />
                <span className="text-slate-400">SSE 事件流</span>
                <span className="ml-auto text-slate-200">{sseLabel}</span>
              </div>

              {/* Scan */}
              <div className="rounded-xl border border-white/8 bg-white/[0.03] px-2.5 py-2" aria-live="polite">
                <div className="flex items-center gap-2">
                  {running ? (
                    <>
                      <Radar size={13} className="animate-spin text-cyan-300 [animation-duration:2.6s]" />
                      <span className="text-cyan-100">扫描中 · {scanPhaseLabel(phase)}</span>
                      <span className="ml-auto flex items-center gap-0.5" aria-hidden>
                        {SCAN_PHASES.map((p, i) => (
                          <span key={p} className={`h-1 w-3 rounded-full ${i <= phaseIndex ? 'bg-cyan-300' : 'bg-white/10'}`} />
                        ))}
                      </span>
                    </>
                  ) : (
                    <>
                      <Radar size={13} className="text-slate-500" />
                      {scan?.last_scan_at ? (
                        <span className="min-w-0 text-slate-400">
                          上次扫描 {relativeFromDate(lastScanDate)} · 发现 <span className="text-slate-200">{scan.last_found}</span>
                          {scan.last_new > 0 ? ` · 新 ${scan.last_new}` : ''} · {formatDuration((scan.last_duration_ms ?? 0) / 1000)}
                        </span>
                      ) : (
                        <span className="text-slate-500">尚未扫描</span>
                      )}
                    </>
                  )}
                </div>
                {running && scan?.last_error && <div className="mt-1 text-[10.5px] text-rose-300">上次错误：{scan.last_error}</div>}
              </div>

              {/* Tailscale */}
              {tailscale || tailscaleCap ? (
                <TripRow tailscale={tailscale} cap={tailscaleCap} />
              ) : null}

              {/* Security */}
              {security && <SecRow security={security} />}

              {degraded && (
                <div className="flex items-center gap-1.5 rounded-xl border border-amber-300/35 bg-amber-400/15 px-2.5 py-2 text-[11px] text-amber-200">
                  <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-amber-300" />
                  降级运行：主动 ARP/ICMP 不可用，详见顶部告警条
                </div>
              )}

              {onRefreshScan && (
                <button
                  type="button"
                  onClick={() => {
                    setPanelOpen(false)
                    onRefreshScan()
                  }}
                  disabled={scanBusy || running}
                  data-testid="topbar-more-scan"
                  className="flex min-h-10 w-full items-center justify-center gap-1.5 rounded-xl border border-white/10 bg-white/[0.04] px-1.5 py-2.5 text-[12px] text-slate-200 active:bg-white/[0.08] disabled:cursor-not-allowed disabled:opacity-45"
                >
                  <RefreshCw size={13} className={running || scanBusy ? 'animate-spin' : ''} />
                  {running ? '扫描进行中…' : '刷新扫描'}
                </button>
              )}
            </div>
          </div>
        )}
      </div>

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

/** Mobile status panel row: Tailscale summary. */
function TripRow({ tailscale, cap }: { tailscale?: TailscaleSystemStatus; cap?: TailscaleCapability }) {
  const available = tailscale ? tailscale.available !== false : cap?.available === true
  const peers = tailscale?.peer_count ?? cap?.node_count
  const online = tailscale?.online_count
  const tailnet = tailscale?.tailnet || tailscale?.magic_dns_suffix || cap?.tailnet
  const reason = tailscale?.reason || tailscale?.error || cap?.reason
  return (
    <div
      className={[
        'flex flex-wrap items-center gap-x-2 gap-y-0.5 rounded-xl border px-2.5 py-2',
        available ? 'border-teal-300/25 bg-teal-400/[0.07] text-teal-100' : 'border-white/8 bg-white/[0.03] text-slate-400',
      ].join(' ')}
      data-testid="topbar-more-tailscale"
    >
      <Waypoints size={13} className={available ? 'text-teal-300' : 'text-slate-500'} />
      {available ? (
        <>
          <span className="font-semibold text-teal-100">Tailscale</span>
          <span className="text-teal-200/85">
            {peers ?? 0} 节点{online != null ? `（${online} 在线）` : ''}
          </span>
          {tailnet && <span className="w-full truncate font-mono text-[10px] text-teal-200/60">{tailnet}</span>}
        </>
      ) : (
        <span className="min-w-0 text-slate-400">Tailscale 不可用{reason ? `：${reason}` : ''}</span>
      )}
    </div>
  )
}

/** Mobile status panel row: security summary. */
function SecRow({ security }: { security: SystemSecuritySummary }) {
  const riskKey = security.risk ?? 'none'
  const meta = securityRiskMeta(riskKey)
  const Icon = riskKey === 'none' ? ShieldCheck : ShieldAlert
  const high = riskKey === 'high'
  const unacked = security.unacked_high ?? 0
  return (
    <div
      className={[
        'flex flex-wrap items-center gap-x-2 gap-y-0.5 rounded-xl border px-2.5 py-2',
        high
          ? 'border-rose-300/45 bg-rose-500/15 text-rose-100'
          : riskKey === 'medium'
            ? 'border-amber-300/35 bg-amber-400/12 text-amber-100'
            : riskKey === 'low'
              ? 'border-blue-300/30 bg-blue-400/10 text-blue-100'
              : 'border-emerald-300/25 bg-emerald-400/[0.07] text-emerald-100',
      ].join(' ')}
      data-testid="topbar-more-security"
    >
      <Icon size={13} className={high ? 'animate-pulse text-rose-300' : ''} />
      <span className="font-semibold">安全</span>
      <span>{meta.label}</span>
      {unacked > 0 && (
        <span className="ml-auto rounded-full bg-rose-400/25 px-1.5 py-px font-mono text-[10px] text-rose-100">{unacked} 高危</span>
      )}
      {security.exposure_risk && (
        <span className="w-full text-[10.5px] text-slate-400">
          公网暴露 {security.exposure_risk}
          {security.exposure_score != null ? ` · 评分 ${security.exposure_score}` : ''} · 24h 事件 {security.events_24h ?? 0}
        </span>
      )}
    </div>
  )
}

/** Compact top-bar summary: "Tailscale N 节点（M 在线）" or the unavailable reason. */
function TailscaleSummary({
  tailscale,
  cap,
}: {
  tailscale?: TailscaleSystemStatus
  cap?: TailscaleCapability
}) {
  // Older backends expose neither field — render nothing.
  if (!tailscale && !cap) return null
  const available = tailscale ? tailscale.available !== false : cap?.available === true
  const peers = tailscale?.peer_count ?? cap?.node_count
  const online = tailscale?.online_count
  const tailnet = tailscale?.tailnet || tailscale?.magic_dns_suffix || cap?.tailnet
  const reason = tailscale?.reason || tailscale?.error || cap?.reason
  const lastSync = parseServerTime(tailscale?.last_sync_at)
  return (
    <div
      className={[
        'hidden items-center gap-1.5 rounded-xl border px-2.5 py-1.5 text-[11px] md:flex',
        available ? 'border-teal-300/25 bg-teal-400/[0.07] text-teal-100' : 'border-white/8 bg-white/[0.03] text-slate-400',
      ].join(' ')}
      data-testid="topbar-tailscale"
      title={
        available
          ? [
              `Tailscale tailnet${tailnet ? `：${tailnet}` : ''}`,
              `节点：${peers ?? '—'}${online != null ? `（${online} 在线）` : ''}`,
              tailscale?.self_ip ? `本机：${tailscale.self_ip}` : '',
              lastSync ? `上次同步：${relativeFromDate(lastSync)}` : '',
            ]
              .filter(Boolean)
              .join('\n')
          : `Tailscale 不可用${reason ? `：${reason}` : ''}（可选增强，不影响局域网发现）`
      }
    >
      <Waypoints size={13} className={available ? 'text-teal-300' : 'text-slate-500'} />
      {available ? (
        <span className="whitespace-nowrap">
          <span className="font-semibold text-teal-100">Tailscale</span>{' '}
          <span className="text-teal-200/85">
            {peers ?? 0} 节点{online != null ? `（${online} 在线）` : ''}
          </span>
        </span>
      ) : (
        <span className="max-w-[180px] truncate whitespace-nowrap">Tailscale 不可用</span>
      )}
    </div>
  )
}

/** Compact top-bar security badge: risk chip + unacked high count. */
function SecurityBadge({ security }: { security: SystemSecuritySummary }) {
  const riskKey = security.risk ?? 'none'
  const meta = securityRiskMeta(riskKey)
  const Icon = riskKey === 'none' ? ShieldCheck : ShieldAlert
  const high = riskKey === 'high'
  const unacked = security.unacked_high ?? 0
  const events = security.events_24h ?? 0
  void SECURITY_RISK_META
  return (
    <div
      className={[
        'hidden items-center gap-1.5 rounded-xl border px-2.5 py-1.5 text-[11px] md:flex',
        high
          ? 'border-rose-300/45 bg-rose-500/15 text-rose-100 shadow-[0_0_22px_-8px_rgba(251,113,133,0.7)]'
          : riskKey === 'medium'
            ? 'border-amber-300/35 bg-amber-400/12 text-amber-100'
            : riskKey === 'low'
              ? 'border-blue-300/30 bg-blue-400/10 text-blue-100'
              : 'border-emerald-300/25 bg-emerald-400/[0.07] text-emerald-100',
      ].join(' ')}
      data-testid="topbar-security"
      data-risk={riskKey}
      title={[
        `安全中心：${meta.label}（${riskKey}）`,
        `24h 事件：${events}`,
        `未确认高危：${unacked}`,
        `网关 MAC：${security.gateway_mac_matches === false ? '已变化' : '与基线一致'}`,
        `公网暴露：${security.exposure_risk ?? 'none'}${security.exposure_score != null ? `（评分 ${security.exposure_score}）` : ''}`,
        `启用中的 Webhook：${security.webhooks_enabled ?? 0}`,
      ].join('\n')}
    >
      <Icon size={13} className={high ? 'animate-pulse text-rose-300' : ''} />
      <span className="whitespace-nowrap">
        <span className="font-semibold">安全</span> {meta.label}
      </span>
      {unacked > 0 && (
        <span className="rounded-full bg-rose-400/25 px-1.5 py-px font-mono text-[10px] text-rose-100">
          {unacked} 高危
        </span>
      )}
    </div>
  )
}
