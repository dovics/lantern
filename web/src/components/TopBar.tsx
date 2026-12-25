import { useEffect, useState, type ReactNode } from 'react'
import { Command, Globe, Monitor, RefreshCw, Radar } from 'lucide-react'
import type { ScanStatus } from '../api/types'
import {
  formatDuration,
  parseServerTime,
  relativeFromDate,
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
}

const SCAN_PHASES = ['neighbor', 'arp', 'mdns', 'ssdp'] as const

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
}: TopBarProps) {
  const [now, setNow] = useState(() => new Date())

  useEffect(() => {
    const t = window.setInterval(() => setNow(new Date()), 30_000)
    return () => window.clearInterval(t)
  }, [])
  void now

  const sseLabel = sseStatus === 'open' ? '实时连接' : sseStatus === 'connecting' ? '连接中' : '已断开'
  const sseColor =
    sseStatus === 'open'
      ? 'bg-emerald-400 shadow-[0_0_8px_rgba(52,211,153,0.9)]'
      : sseStatus === 'connecting'
        ? 'bg-amber-400 animate-pulse'
        : 'bg-rose-500'

  const running = scanRunning ?? scan?.running ?? false
  const phase = scanPhase ?? scan?.phase
  const phaseIndex = SCAN_PHASES.indexOf((phase ?? '') as (typeof SCAN_PHASES)[number])
  const lastScanDate = parseServerTime(scan?.last_scan_at)

  return (
    <header className="glass relative z-20 flex h-14 shrink-0 items-center gap-3 rounded-2xl px-3.5">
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
          <div className="mt-1 hidden text-[9.5px] font-medium tracking-[0.18em] text-slate-500 uppercase sm:block">
            LAN Awareness
          </div>
        </div>
      </div>

      <div className="mx-0.5 hidden h-6 w-px bg-white/10 sm:block" />

      {/* LAN summary */}
      <div className="hidden items-center gap-2 text-[12px] text-slate-300 sm:flex">
        <Monitor size={14} className="text-slate-500" />
        <span className="whitespace-nowrap">
          <span className="font-semibold text-slate-100">{onlineCount}</span>
          <span className="text-slate-500"> / {totalCount} 台在线</span>
        </span>
      </div>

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
      <div className="hidden items-center gap-1.5 lg:flex">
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
            title={running ? '扫描正在进行中' : '触发手动扫描（ARP + mDNS + SSDP）'}
            className="flex items-center gap-1 rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-1.5 text-[11px] text-slate-300 transition-colors hover:border-cyan-300/35 hover:text-cyan-200 disabled:cursor-not-allowed disabled:opacity-45"
          >
            <RefreshCw size={12} className={running || scanBusy ? 'animate-spin' : ''} />
            <span className="hidden xl:inline">刷新扫描</span>
          </button>
        )}
      </div>

      {/* Public IP */}
      <div
        className={[
          'hidden items-center gap-2 rounded-xl border px-3 py-1.5 transition-colors md:flex',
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

      {/* SSE status */}
      <div
        className="flex items-center gap-1.5 rounded-xl border border-white/8 bg-white/[0.03] px-2.5 py-1.5 text-[11px] text-slate-400"
        title={`SSE 事件流：${sseLabel}`}
      >
        <span className={`h-1.5 w-1.5 rounded-full ${sseColor}`} />
        <span className="hidden sm:inline">{sseLabel}</span>
      </div>

      {/* Clock */}
      <div className="hidden font-mono text-[11.5px] text-slate-500 xl:block">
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
