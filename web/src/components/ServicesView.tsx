import { useEffect, useMemo, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { AnimatePresence, motion } from 'framer-motion'
import {
  ArrowUpRight,
  CheckCircle2,
  Clock,
  Copy,
  ExternalLink,
  Info,
  Network,
  Radar,
  RefreshCw,
  Search,
  TriangleAlert,
  Waypoints,
  X,
  Terminal,
} from 'lucide-react'
import { ApiError, errorMessage, rescanServices } from '../api/client'
import type { Device, ServiceEntry, ServiceRescanInput } from '../api/types'
import { queryKeys, useServicesQuery } from '../hooks/queries'
import {
  beginServiceScan,
  finishServiceScanLocally,
  getServiceScanState,
  isRescanUnsupportedError,
  markRescanUnsupported,
  probeRescanSupport,
  useServiceScanState,
} from '../hooks/serviceScan'
import { deviceTitle, formatDateTime, relativeTime } from '../lib/deviceMeta'
import { SERVICE_KIND_META, SERVICE_KIND_ORDER, serviceAction, serviceKindMeta } from '../lib/phase2'
import { useNav } from './NavContext'
import { useToast } from './Toast'

type NetFilter = 'all' | 'lan' | 'tailnet'

interface ServicesViewProps {
  devices: Device[]
  demo: boolean
  /** Open the SSH view on this device (terminal / files). */
  onSshService?: (deviceId: number, host?: string, port?: number) => void
}

/** True when a failed request means "this backend does not implement Phase 2". */
export function isBackendNotReady(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 404 || err.status === 501)
}

export function backendNotReadyText(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 404) return '后端尚未提供该接口（404）——Phase 2 后端尚未就绪，更新后端后此处会自动出现数据。'
    if (err.status === 503) return `后端接口暂不可用（503）：${err.message || '服务未启用'}`
    if (err.status === 0) return '无法连接后端服务（当前可能为演示模式）。'
  }
  return 'Phase 2 后端尚未就绪。'
}

type CatalogFilter = 'all' | (typeof SERVICE_KIND_ORDER)[number]

export function ServicesView({ devices, demo, onSshService }: ServicesViewProps) {
  const toast = useToast()
  const nav = useNav()
  const queryClient = useQueryClient()
  const [filter, setFilter] = useState<CatalogFilter>('all')
  const [net, setNet] = useState<NetFilter>('all')
  const [search, setSearch] = useState('')
  const scan = useServiceScanState()
  const [scope, setScope] = useState<'lan' | 'all' | 'tailnet'>(scan.lastScope ?? 'lan')
  const [submitting, setSubmitting] = useState(false)
  const [fullTarget, setFullTarget] = useState<Device | null>(null)
  const [deviceGroupOpen, setDeviceGroupOpen] = useState(() => typeof window === 'undefined' || window.innerWidth >= 768)
  const lastFinishSeq = useRef(scan.finishSeq)

  // Ask the backend (once) whether manual rescans are supported; an older
  // backend answers 405/404 and the scan UI is hidden.
  useEffect(() => {
    if (!demo) probeRescanSupport()
  }, [demo])

  // Reset the "scanning" flag when the scan finishes (done, error or timeout).
  useEffect(() => {
    if (scan.finishSeq === lastFinishSeq.current) return
    lastFinishSeq.current = scan.finishSeq
    setSubmitting(false)
    if (scan.finishKind === 'done') {
      const found = scan.finishFoundPorts
      const modeLabel = scan.finishMode === 'full' ? '全端口扫描' : '服务重扫'
      toast.push(
        `${modeLabel}完成${found != null ? `：共发现 ${found} 个开放端口` : ''}`,
        'success',
      )
    } else if (scan.finishKind === 'error') {
      toast.push(`服务扫描失败：${scan.finishError || '未知错误'}`, 'warn')
    } else if (scan.finishKind === 'timeout') {
      toast.push('服务扫描超时：进度已停止刷新，正在重新读取结果', 'warn')
    }
    void queryClient.invalidateQueries({ queryKey: queryKeys.services })
    void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
  }, [scan.finishSeq, scan.finishKind, scan.finishFoundPorts, scan.finishMode, scan.finishError, queryClient, toast])

  // Local timeout: if no SSE progress arrives for a long time, stop waiting.
  useEffect(() => {
    if (!scan.active) return
    const startedAtLocal = scan.startedAtLocal ?? Date.now()
    const updatedAt = scan.updatedAt ?? startedAtLocal
    const t = window.setInterval(() => {
      const now = Date.now()
      const full = scan.mode === 'full'
      const idleLimit = full ? 45_000 : 15_000
      const totalLimit = full ? 11 * 60_000 : 4 * 60_000
      if (now - updatedAt > idleLimit || now - startedAtLocal > totalLimit) {
        finishServiceScanLocally('timeout')
      }
    }, 2_000)
    return () => window.clearInterval(t)
  }, [scan.active, scan.mode, scan.startedAtLocal, scan.updatedAt])

  const startRescan = async (input: ServiceRescanInput, opts: { resetSubmitting?: boolean } = {}) => {
    if (demo) {
      toast.push('演示模式：无法触发真实服务扫描', 'warn')
      return
    }
    setSubmitting(true)
    try {
      const res = await rescanServices(input)
      beginServiceScan(input, res)
      if (res.running === false || !getServiceScanState().active) {
        // Backend answered with an already-finished scan; refresh right away.
        setSubmitting(false)
        void queryClient.invalidateQueries({ queryKey: queryKeys.services })
        void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
        toast.push('服务重扫已完成', 'success')
        return
      }
      const n = res.device_ids?.length ?? 1
      toast.push(
        `${input.mode === 'full' ? '全端口扫描' : '服务重扫'}已开始（${n} 台设备${res.total_ports ? `，${res.total_ports} 个端口` : ''}）`,
        'info',
      )
    } catch (err) {
      setSubmitting(false)
      if (isRescanUnsupportedError(err)) {
        markRescanUnsupported()
        toast.push('当前后端版本不支持手动服务扫描', 'warn')
      } else if (err instanceof ApiError && err.status === 409) {
        toast.push(errorMessage(err.body, err.message || '服务扫描正在进行中'), 'warn')
      } else {
        toast.push(`无法开始服务扫描：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
      }
      if (opts.resetSubmitting !== false) setSubmitting(false)
    }
  }

  const scanningActive = scan.active || submitting
  const rescanSupported = scan.support === 'supported' && !demo

  const startQuick = (scopeArg: 'lan' | 'all' | 'tailnet') => {
    if (scanningActive) return
    setScope(scopeArg)
    void startRescan({ scope: scopeArg, mode: 'quick' })
  }

  const startDeviceQuick = (deviceId: number) => {
    if (scanningActive) return
    void startRescan({ device_id: deviceId, mode: 'quick' })
  }

  const confirmFullScan = () => {
    const d = fullTarget
    setFullTarget(null)
    if (!d || scanningActive) return
    void startRescan({ device_id: d.id, mode: 'full' })
  }

  const query = useServicesQuery()
  const services = useMemo(() => query.data?.services ?? [], [query.data])
  const notReady = query.isError && (isBackendNotReady(query.error) || (query.error instanceof ApiError && query.error.status === 503))
  const hardError = query.isError && !notReady

  // Kind counts from the full list (backend by_kind first, computed fallback).
  const kindCounts = useMemo(() => {
    const counts: Record<string, number> = {}
    for (const s of services) {
      const k = s.kind && s.kind in SERVICE_KIND_META ? s.kind : 'other'
      counts[k] = (counts[k] ?? 0) + 1
    }
    return counts
  }, [services])

  const deviceById = useMemo(() => {
    const m = new Map<number, Device>()
    for (const d of devices) m.set(d.id, d)
    return m
  }, [devices])

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase()
    return services.filter((s) => {
      if (filter !== 'all' && (s.kind ?? 'other') !== filter) return false
      if (net !== 'all') {
        const network = s.network ?? deviceById.get(s.device_id)?.network ?? 'lan'
        if (network !== net) return false
      }
      if (!q) return true
      const hay = [s.label, s.device_name, s.ip, s.reason, s.kind, ...(s.ports ?? []).map(String)]
        .filter(Boolean)
        .join(' ')
        .toLowerCase()
      return hay.includes(q)
    })
  }, [services, filter, net, search, deviceById])

  const openService = (s: ServiceEntry) => {
    if (!s.url || !serviceAction(s).canOpen) return
    window.open(s.url, '_blank', 'noopener,noreferrer')
  }

  const copyText = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text)
      toast.push(`已复制：${text}`, 'success')
    } catch {
      toast.push(`${text}（浏览器禁止访问剪贴板，请手动复制）`, 'warn')
    }
  }

  const openDevice = (s: ServiceEntry) => {
    const d = deviceById.get(s.device_id)
    if (!d) return
    nav.openDevice({ view: 'topology', deviceId: d.id, deviceName: deviceTitle(d) })
  }

  const total = services.length
  const updated = query.data?.updated_at

  return (
    <div className="flex h-full min-h-0 flex-col gap-3" data-testid="services-view">
      {/* Header */}
      <div className="glass flex shrink-0 flex-wrap items-center gap-3 rounded-2xl px-4 py-3">
        <div className="flex min-w-0 items-center gap-2.5">
          <span className="flex h-9 w-9 items-center justify-center rounded-xl border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
            <Network size={17} />
          </span>
          <div className="min-w-0">
            <div className="text-[14px] font-semibold text-slate-100">服务目录</div>
            <div className="truncate text-[11px] text-slate-500">
              发现 LAN / Tailscale 设备上提供 HTTP、SSH、NAS、打印机等服务的入口
            </div>
          </div>
        </div>
        <div className="ml-auto flex flex-wrap items-center justify-end gap-2">
          {updated != null && (
            <span className="hidden text-[10.5px] text-slate-600 sm:inline">
              更新于 {new Date((updated > 1e12 ? updated : updated * 1000)).toLocaleTimeString()}
            </span>
          )}
          {rescanSupported && (
            <>
              <label className="sr-only" htmlFor="services-rescan-scope">
                扫描范围
              </label>
              <select
                id="services-rescan-scope"
                value={scope}
                onChange={(e) => setScope(e.target.value as 'lan' | 'all' | 'tailnet')}
                disabled={scanningActive}
                data-testid="services-rescan-scope"
                title="选择「重新扫描服务」的扫描范围"
                className="rounded-xl border border-white/10 bg-white/[0.04] px-2 py-1.5 text-[11.5px] text-slate-200 outline-none transition-colors hover:border-cyan-300/40 focus:border-cyan-300/50 disabled:opacity-50"
              >
                <option value="lan" className="bg-slate-900">
                  仅局域网
                </option>
                <option value="all" className="bg-slate-900">
                  局域网 + Tailscale
                </option>
                <option value="tailnet" className="bg-slate-900">
                  仅 Tailscale
                </option>
              </select>
              <button
                type="button"
                onClick={() => startQuick(scope)}
                disabled={scanningActive || submitting || demo}
                data-testid="services-rescan"
                title={
                  scanningActive
                    ? '服务扫描正在进行中'
                    : '按当前指纹端口（含自定义端口）重新扫描所选范围内的设备'
                }
                className="flex items-center gap-1.5 rounded-xl border border-cyan-300/30 bg-cyan-400/12 px-3 py-1.5 text-[12px] font-medium text-cyan-100 transition-colors hover:border-cyan-300/55 hover:bg-cyan-400/18 disabled:cursor-not-allowed disabled:opacity-55"
              >
                {scanningActive ? (
                  <RefreshCw size={13} className="animate-spin" />
                ) : (
                  <Radar size={13} />
                )}
                {scanningActive ? '扫描中…' : '重新扫描服务'}
              </button>
            </>
          )}
          <button
            type="button"
            onClick={() => void query.refetch()}
            disabled={query.isFetching}
            className="flex items-center gap-1.5 rounded-xl border border-white/10 bg-white/[0.04] px-3 py-1.5 text-[12px] text-slate-200 transition-colors hover:border-cyan-300/40 hover:text-cyan-100 disabled:opacity-50"
            data-testid="services-refresh"
          >
            <RefreshCw size={13} className={query.isFetching ? 'animate-spin' : ''} />
            刷新
          </button>
        </div>
      </div>

      {/* Scan progress */}
      {scan.active && (
        <ScanProgress
          scan={scan}
          devices={deviceById}
        />
      )}

      {/* Filters */}
      <div className="glass flex shrink-0 flex-col gap-2.5 rounded-2xl px-4 py-3">
        <div className="flex flex-wrap items-center gap-1.5" data-testid="services-kind-filter">
          <FilterPill active={filter === 'all'} onClick={() => setFilter('all')} label="全部" count={total} />
          {SERVICE_KIND_ORDER.map((k) => {
            const meta = SERVICE_KIND_META[k]
            const Icon = meta.icon
            const count = kindCounts[k] ?? 0
            if (count === 0 && filter !== k) return null
            return (
              <FilterPill
                key={k}
                active={filter === k}
                onClick={() => setFilter(k)}
                label={meta.label}
                count={count}
                icon={<Icon size={12} style={{ color: meta.color }} />}
                testId={`service-kind-${k}`}
              />
            )
          })}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <div className="flex items-center gap-1 rounded-xl border border-white/8 bg-white/[0.03] p-1">
            {(
              [
                ['all', '全部网络', null],
                ['lan', 'LAN', null],
                ['tailnet', 'Tailscale', Waypoints],
              ] as const
            ).map(([key, label, Icon]) => (
              <button
                key={key}
                type="button"
                onClick={() => setNet(key)}
                data-testid={`service-net-${key}`}
                aria-pressed={net === key}
                className={[
                  'flex items-center gap-1 rounded-lg px-2.5 py-1 text-[11.5px] transition-colors',
                  net === key
                    ? key === 'tailnet'
                      ? 'bg-teal-400/18 text-teal-100 ring-1 ring-teal-300/35'
                      : 'bg-cyan-400/16 text-cyan-100 ring-1 ring-cyan-300/35'
                    : 'text-slate-400 hover:text-slate-200',
                ].join(' ')}
              >
                {Icon && <Icon size={11} />}
                {label}
              </button>
            ))}
          </div>
          <div className="relative ml-auto w-full max-w-[280px] min-w-[180px] flex-1 sm:flex-none">
            <Search size={13} className="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 text-slate-500" />
            <input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="搜索服务、设备、端口…"
              data-testid="services-search"
              className="w-full rounded-xl border border-white/10 bg-white/[0.04] py-1.5 pr-7 pl-8 text-[12px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-cyan-300/50"
            />
            {search && (
              <button
                type="button"
                onClick={() => setSearch('')}
                className="absolute top-1/2 right-2 -translate-y-1/2 text-slate-500 hover:text-slate-200"
                aria-label="清除搜索"
              >
                <X size={12} />
              </button>
            )}
          </div>
        </div>
      </div>

      {/* Per-device scan status: last scan time + quick rescan / full port scan */}
      {rescanSupported && devices.length > 0 && (
        <DeviceScanStrip
          devices={devices}
          services={services}
          scanningActive={scanningActive}
          activeDeviceId={scan.active ? scan.deviceId : undefined}
          open={deviceGroupOpen}
          onToggle={() => setDeviceGroupOpen((v) => !v)}
          onQuickRescan={startDeviceQuick}
          onFullScan={(d) => setFullTarget(d)}
        />
      )}

      {/* Body */}
      <div className="min-h-0 flex-1 overflow-y-auto pr-0.5">
        {query.isLoading ? (
          <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-3">
            {Array.from({ length: 6 }).map((_, i) => (
              <div key={i} className="glass h-[150px] animate-pulse rounded-2xl opacity-60" />
            ))}
          </div>
        ) : notReady ? (
          <NotReadyCard
            title={demo ? '后端不可达' : 'Phase 2 后端尚未就绪'}
            text={demo ? '无法连接后端服务，服务目录在连接后端后可用。' : backendNotReadyText(query.error)}
            onRetry={() => void query.refetch()}
          />
        ) : hardError ? (
          <NotReadyCard
            title="读取服务目录失败"
            text={query.error instanceof Error ? query.error.message : '未知错误'}
            onRetry={() => void query.refetch()}
            tone="error"
          />
        ) : total === 0 ? (
          <EmptyCard
            title="尚未发现服务"
            text={
              rescanSupported
                ? '后端已连接，但暂未识别到可访问的服务。点击上方「重新扫描服务」按指纹端口扫描局域网（可在「设置」中追加自定义端口），或对单台局域网设备执行「全端口扫描」。'
                : '后端已连接，但暂未识别到可访问的服务。可在「设置」中配置「服务指纹端口」，或稍后刷新查看后台发现结果。'
            }
            onRetry={() => void query.refetch()}
          />
        ) : filtered.length === 0 ? (
          <EmptyCard
            title="没有符合条件的服务"
            text="尝试清除搜索关键词或切换类型 / 网络过滤。"
            onRetry={
              filter !== 'all' || net !== 'all' || search
                ? () => {
                    setFilter('all')
                    setNet('all')
                    setSearch('')
                  }
                : undefined
            }
            retryLabel="清除过滤"
          />
        ) : (
          <motion.div
            layout
            className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-3"
            data-testid="services-grid"
          >
            <AnimatePresence initial={false}>
              {filtered.map((s) => {
                const meta = serviceKindMeta(s.kind)
                const Icon = meta.icon
                const network = s.network ?? deviceById.get(s.device_id)?.network ?? 'lan'
                const tailnet = network === 'tailnet'
                const st = s.source ? sourceLabel(s.source) : null
                const action = serviceAction(s)
                return (
                  <motion.article
                    key={s.id}
                    layout
                    initial={{ opacity: 0, y: 8 }}
                    animate={{ opacity: 1, y: 0 }}
                    exit={{ opacity: 0, scale: 0.97 }}
                    transition={{ duration: 0.18 }}
                    data-service-id={s.id}
                    data-service-kind={s.kind}
                    data-service-network={network}
                    className="glass group flex flex-col gap-2.5 rounded-2xl p-3.5 transition-colors hover:border-cyan-300/25"
                  >
                    <div className="flex items-start gap-3">
                      <span
                        className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border"
                        style={{
                          borderColor: `${meta.color}40`,
                          background: `${meta.color}18`,
                          color: meta.color,
                        }}
                      >
                        <Icon size={18} />
                      </span>
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-1.5">
                          <span
                            className="truncate text-[13px] font-semibold text-slate-100"
                            title={s.label}
                            data-testid="service-label"
                          >
                            {s.label || s.id}
                          </span>
                          <span
                            className="shrink-0 rounded-full px-1.5 py-px text-[9.5px] font-medium"
                            style={{ background: `${meta.color}1f`, color: meta.color }}
                          >
                            {meta.label}
                          </span>
                          {tailnet && (
                            <span className="shrink-0 rounded-full bg-teal-400/15 px-1.5 py-px text-[9.5px] text-teal-200">
                              Tailscale
                            </span>
                          )}
                        </div>
                        <div className="mt-0.5 flex items-center gap-1.5 text-[11px] text-slate-400">
                          <button
                            type="button"
                            onClick={() => openDevice(s)}
                            disabled={!deviceById.has(s.device_id)}
                            title={
                              deviceById.has(s.device_id)
                                ? '在拓扑图中定位该设备'
                                : `${s.device_name || '设备'}（${s.ip || '无 IP'}）`
                            }
                            data-testid="service-device-link"
                            className="flex min-w-0 items-center gap-1 truncate text-left text-cyan-200/90 underline-offset-2 hover:text-cyan-100 hover:underline disabled:cursor-default disabled:text-slate-400 disabled:no-underline"
                          >
                            <span className="truncate">{s.device_name || deviceById.get(s.device_id)?.hostname || '未知设备'}</span>
                            <ArrowUpRight size={10} className="shrink-0 opacity-70" />
                          </button>
                          <span className="font-mono text-[10.5px] text-slate-500">{s.ip || '—'}</span>
                        </div>
                      </div>
                    </div>

                    <div className="flex flex-wrap items-center gap-1.5 text-[10.5px]">
                      {(s.ports ?? []).length > 0 && (
                        <span className="rounded-md border border-white/8 bg-white/[0.03] px-1.5 py-0.5 font-mono text-slate-300">
                          :{(s.ports ?? []).join(', :')}
                        </span>
                      )}
                      {s.protocol && (
                        <span className="rounded-md bg-white/[0.04] px-1.5 py-0.5 font-mono text-slate-400">
                          {s.protocol}
                        </span>
                      )}
                      {st && (
                        <span
                          className="rounded-md bg-white/[0.04] px-1.5 py-0.5 text-slate-500"
                          title={
                            typeof s.confidence === 'number' ? `置信度 ${Math.round(s.confidence * 100)}%` : undefined
                          }
                        >
                          {st}
                          {typeof s.confidence === 'number' && s.confidence > 0 && s.confidence < 1
                            ? ` · ${Math.round(s.confidence * 100)}%`
                            : ''}
                        </span>
                      )}
                    </div>

                    {s.reason && (
                      <p
                        className="line-clamp-2 text-[11px] leading-relaxed text-slate-400"
                        title={s.reason}
                        data-testid="service-reason"
                      >
                        {s.reason}
                      </p>
                    )}

                    <div className="mt-auto flex flex-wrap items-center gap-2 pt-0.5">
                      <button
                        type="button"
                        onClick={() => openService(s)}
                        disabled={!action.canOpen}
                        title={
                          action.canOpen
                            ? s.url || '在新标签页打开'
                            : action.hint || '该服务没有可直接打开的 URL'
                        }
                        data-testid="service-open"
                        aria-disabled={!action.canOpen}
                        className={[
                          'flex items-center gap-1.5 rounded-xl px-3 py-1.5 text-[12px] font-semibold transition-all',
                          action.canOpen
                            ? 'bg-gradient-to-r from-cyan-400 to-blue-500 text-slate-950 hover:opacity-90'
                            : 'cursor-not-allowed border border-white/8 bg-white/[0.03] text-slate-600',
                        ].join(' ')}
                      >
                        <ExternalLink size={12} /> 打开 ↗
                      </button>
                      {s.kind === 'ssh' && onSshService && (() => {
                        const sshPort = s.ports?.[0]
                        return (
                          <button
                            type="button"
                            onClick={() => onSshService(s.device_id, s.ip, sshPort)}
                            title="在 LANtern 中打开 SSH 终端 / 文件"
                            data-testid="service-open-ssh"
                            className="flex items-center gap-1.5 rounded-xl border border-cyan-300/25 bg-cyan-400/10 px-2.5 py-1.5 text-[11.5px] font-medium text-cyan-100 hover:border-cyan-300/50 hover:bg-cyan-400/15"
                          >
                            <Terminal size={12} /> 打开终端
                          </button>
                        )
                      })()}
                      {action.copyValue && action.copyLabel && (
                        <button
                          type="button"
                          onClick={() => void copyText(action.copyValue as string)}
                          className="flex min-w-0 items-center gap-1.5 rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-1.5 font-mono text-[11px] text-slate-300 hover:border-cyan-300/40 hover:text-cyan-100"
                          title={action.copyTitle}
                          data-testid={s.kind === 'ssh' ? 'service-copy-ssh' : 'service-copy'}
                        >
                          <Copy size={11} className="shrink-0" />
                          <span className="truncate">{action.copyLabel}</span>
                        </button>
                      )}
                      {s.kind === 'rdp' && (
                        <span
                          className="text-[10px] text-slate-500"
                          title={action.hint}
                          data-testid="service-rdp-hint"
                        >
                          mstsc /v:{action.copyValue}
                        </span>
                      )}
                      {rescanSupported && deviceById.has(s.device_id) && (
                        <button
                          type="button"
                          onClick={() => startDeviceQuick(s.device_id)}
                          disabled={scanningActive}
                          title={`重新扫描 ${s.device_name || deviceById.get(s.device_id)?.hostname || '该设备'} 的常用服务端口`}
                          data-testid="service-rescan-device"
                          className="ml-auto flex items-center gap-1 rounded-xl border border-white/10 bg-white/[0.03] px-2 py-1.5 text-[10.5px] text-slate-400 transition-colors hover:border-cyan-300/40 hover:text-cyan-100 disabled:cursor-not-allowed disabled:opacity-45"
                        >
                          <Radar size={11} className={scan.active && scan.deviceId === s.device_id ? 'animate-spin' : ''} />
                          重扫此设备
                        </button>
                      )}
                    </div>
                  </motion.article>
                )
              })}
            </AnimatePresence>
          </motion.div>
        )}
      </div>

      <FullScanDialog
        device={fullTarget}
        deviceIps={fullTarget?.ip || ''}
        disabled={scanningActive}
        onCancel={() => setFullTarget(null)}
        onConfirm={confirmFullScan}
      />
    </div>
  )
}

function FilterPill({
  active,
  onClick,
  label,
  count,
  icon,
  testId,
}: {
  active: boolean
  onClick: () => void
  label: string
  count: number
  icon?: React.ReactNode
  testId?: string
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      data-testid={testId}
      aria-pressed={active}
      className={[
        'flex items-center gap-1.5 rounded-full px-2.5 py-1 text-[11.5px] transition-colors',
        active
          ? 'bg-cyan-400/16 text-cyan-100 ring-1 ring-cyan-300/35'
          : 'text-slate-400 hover:bg-white/[0.05] hover:text-slate-200',
      ].join(' ')}
    >
      {icon}
      <span className="whitespace-nowrap">{label}</span>
      <span
        className={[
          'rounded-full px-1.5 py-px font-mono text-[10px]',
          active ? 'bg-cyan-400/20 text-cyan-100' : 'bg-white/5 text-slate-500',
        ].join(' ')}
      >
        {count}
      </span>
    </button>
  )
}

function sourceLabel(source: string): string {
  switch (source) {
    case 'port':
      return '端口探测'
    case 'service':
      return '服务标签'
    case 'device':
      return '设备特征'
    case 'mdns':
      return 'mDNS'
    case 'mdns-srv':
      return 'mDNS SRV'
    case 'ssdp':
      return 'SSDP'
    case 'type':
      return '设备类型'
    case 'http':
      return 'HTTP 指纹'
    default:
      return source
  }
}

function NotReadyCard({
  title,
  text,
  onRetry,
  tone = 'muted',
}: {
  title: string
  text: string
  onRetry: () => void
  tone?: 'muted' | 'error'
}) {
  return (
    <div className="flex h-full items-center justify-center p-6" data-testid="services-not-ready">
      <div className="glass flex max-w-[460px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
        <div
          className={[
            'flex h-12 w-12 items-center justify-center rounded-full border',
            tone === 'error'
              ? 'border-rose-300/30 bg-rose-400/10 text-rose-200'
              : 'border-cyan-300/25 bg-cyan-400/10 text-cyan-200',
          ].join(' ')}
        >
          <Info size={22} />
        </div>
        <div className="text-[14.5px] font-semibold text-slate-100">{title}</div>
        <div className="text-[12px] leading-relaxed text-slate-400">{text}</div>
        <button
          type="button"
          onClick={onRetry}
          className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-1.5 text-[12px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
        >
          <RefreshCw size={13} /> 重试
        </button>
      </div>
    </div>
  )
}

function EmptyCard({
  title,
  text,
  onRetry,
  retryLabel = '刷新',
}: {
  title: string
  text: string
  onRetry?: () => void
  retryLabel?: string
}) {
  return (
    <div className="flex h-full items-center justify-center p-6" data-testid="services-empty">
      <div className="glass flex max-w-[440px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
        <div className="flex h-12 w-12 items-center justify-center rounded-full border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
          <Network size={22} />
        </div>
        <div className="text-[14.5px] font-semibold text-slate-100">{title}</div>
        <div className="text-[12px] leading-relaxed text-slate-400">{text}</div>
        {onRetry && (
          <button
            type="button"
            onClick={onRetry}
            className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-1.5 text-[12px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
          >
            <RefreshCw size={13} /> {retryLabel}
          </button>
        )}
      </div>
    </div>
  )
}

/** Live progress for an in-flight quick or full service scan (SSE driven). */
function ScanProgress({
  scan,
  devices,
}: {
  scan: ServiceScanLike
  devices: Map<number, Device>
}) {
  const isFull = scan.mode === 'full'
  const total = scan.totalPorts && scan.totalPorts > 0 ? scan.totalPorts : 0
  const done = Math.min(scan.donePorts ?? 0, total || Number.MAX_SAFE_INTEGER)
  const pct = total > 0 ? Math.max(0, Math.min(100, Math.round((done / total) * 100))) : null
  const dev = scan.deviceId != null ? devices.get(scan.deviceId) : undefined
  const devName =
    dev != null
      ? deviceTitle(dev)
      : scan.deviceId != null
        ? `设备 #${scan.deviceId}`
        : scan.deviceIds && scan.deviceIds.length > 0
          ? `${scan.deviceIds.length} 台设备`
          : undefined
  const openPorts = scan.openPorts ?? []
  const phaseLabel =
    scan.phase === 'enrich' ? '指纹识别中' : scan.phase === 'done' ? '已完成' : '扫描端口'
  return (
    <div
      className="glass shrink-0 rounded-2xl px-4 py-3"
      data-testid="services-scan-progress"
      role="status"
      aria-live="polite"
    >
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[12px] text-slate-200">
        <span className="flex items-center gap-1.5 font-medium text-cyan-100">
          <Radar size={13} className="animate-spin" />
          {isFull ? '全端口扫描中' : '服务扫描中'}
        </span>
        <span className="text-slate-400" data-testid="services-scan-progress-text">
          {phaseLabel}
          {total > 0 ? ` ${done}/${total} 端口` : ''}
          {pct != null ? `（${pct}%）` : ''}
          {devName ? ` · ${devName}` : ''}
        </span>
        {openPorts.length > 0 && (
          <span className="font-mono text-[11px] text-emerald-200/90" data-testid="services-scan-found">
            已发现 {openPorts.length} 个开放端口{isFull ? `：${openPorts.slice(0, 16).join(', ')}${openPorts.length > 16 ? '…' : ''}` : ''}
          </span>
        )}
      </div>
      <div className="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-white/8">
        <div
          className={[
            'h-full rounded-full transition-all duration-300',
            pct == null ? 'w-full animate-pulse bg-cyan-400/40' : 'bg-gradient-to-r from-cyan-400 to-blue-500',
          ].join(' ')}
          style={pct == null ? undefined : { width: `${pct}%` }}
          data-testid="services-scan-progress-bar"
        />
      </div>
    </div>
  )
}

/** Minimal structural type accepted by ScanProgress (keeps the store decoupled). */
interface ServiceScanLike {
  mode?: string
  deviceId?: number
  deviceIds?: number[]
  phase?: string
  donePorts?: number
  totalPorts?: number
  openPorts?: number[]
}

/**
 * Per-device scan status strip: last port scan time (ports_scanned_at),
 * last result (open ports), mDNS SRV instances, quick rescan and full port
 * scan entry points (full scan is LAN-only).
 */
function DeviceScanStrip({
  devices,
  services,
  scanningActive,
  activeDeviceId,
  open,
  onToggle,
  onQuickRescan,
  onFullScan,
}: {
  devices: Device[]
  services: ServiceEntry[]
  scanningActive: boolean
  activeDeviceId?: number
  open: boolean
  onToggle: () => void
  onQuickRescan: (deviceId: number) => void
  onFullScan: (device: Device) => void
}) {
  // Service counts per device for the "上次结果" summary.
  const serviceCounts = useMemo(() => {
    const m = new Map<number, number>()
    for (const s of services) m.set(s.device_id, (m.get(s.device_id) ?? 0) + 1)
    return m
  }, [services])
  // Only devices with services or on the LAN need a scan row? Show all except
  // tailnet rows (tailnet quick scan is via the top scope), but keep it compact.
  const rows = devices
  return (
    <div className="glass shrink-0 rounded-2xl px-4 py-2.5" data-testid="services-device-scan">
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={open}
        data-testid="services-device-scan-toggle"
        className="flex w-full items-center gap-2 text-left text-[12px] font-medium text-slate-200"
      >
        <Clock size={13} className="text-cyan-300" />
        设备扫描状态
        <span className="text-[10.5px] font-normal text-slate-500">
          {rows.length} 台设备 · 上次扫描时间与按设备重扫 / 全端口扫描
        </span>
        <span className="ml-auto text-[10.5px] text-slate-500">{open ? '收起' : '展开'}</span>
      </button>
      {open && (
        <div className="mt-2 flex max-h-[220px] flex-col gap-1.5 overflow-y-auto pr-0.5 md:max-h-[180px]">
          {rows.map((d) => {
            const tailnet = (d.network ?? 'lan') === 'tailnet'
            const scannedAt = d.ports_scanned_at
            const openPorts = d.open_ports ?? []
            const mdns = d.mdns_services ?? []
            const svcCount = serviceCounts.get(d.id) ?? 0
            const busy = scanningActive && activeDeviceId === d.id
            return (
              <div
                key={d.id}
                className="flex flex-wrap items-center gap-x-2.5 gap-y-1 rounded-xl border border-white/8 bg-white/[0.03] px-3 py-2"
                data-testid={`device-scan-row-${d.id}`}
              >
                <div className="min-w-0 flex-1 basis-[190px]">
                  <div className="flex items-center gap-1.5 text-[12px] text-slate-200">
                    <span className="truncate">{deviceTitle(d)}</span>
                    <span className="font-mono text-[10px] text-slate-500">{d.ip || '—'}</span>
                    {tailnet && (
                      <span className="shrink-0 rounded-full bg-teal-400/15 px-1.5 py-px text-[9px] text-teal-200">
                        Tailscale
                      </span>
                    )}
                  </div>
                  <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[10.5px] text-slate-500">
                    <span
                      data-testid={`device-scan-last-${d.id}`}
                      title={scannedAt ? formatDateTime(scannedAt) : '该设备尚未经过端口扫描'}
                    >
                      {scannedAt
                        ? `上次扫描：${relativeTime(scannedAt)}`
                        : '尚未扫描'}
                    </span>
                    <span
                      data-testid={`device-scan-result-${d.id}`}
                      title={openPorts.length > 0 ? `开放端口：${openPorts.join(', ')}` : undefined}
                    >
                      上次结果：{openPorts.length > 0 ? `开放 ${openPorts.length} 个端口` : '无开放端口'}
                      {svcCount > 0 ? ` · ${svcCount} 项服务` : ''}
                    </span>
                    {mdns.length > 0 && (
                      <span
                        className="truncate text-slate-400"
                        title={mdns
                          .map((m) => `${m.service}${m.port ? `:${m.port}` : ''}${m.name ? ` (${m.name})` : ''}`)
                          .join('\n')}
                        data-testid={`device-mdns-${d.id}`}
                      >
                        mDNS：{mdns.slice(0, 3).map((m) => `${m.service}${m.port ? `:${m.port}` : ''}`).join('、')}
                        {mdns.length > 3 ? ` 等 ${mdns.length} 项` : ''}
                      </span>
                    )}
                  </div>
                </div>
                <div className="flex shrink-0 items-center gap-1.5">
                  <button
                    type="button"
                    onClick={() => onQuickRescan(d.id)}
                    disabled={scanningActive}
                    data-testid={`device-rescan-${d.id}`}
                    title="按指纹端口快速重扫此设备"
                    className="flex items-center gap-1 rounded-lg border border-white/10 bg-white/[0.04] px-2 py-1 text-[10.5px] text-slate-300 transition-colors hover:border-cyan-300/40 hover:text-cyan-100 disabled:cursor-not-allowed disabled:opacity-45"
                  >
                    <Radar size={11} className={busy ? 'animate-spin' : ''} />
                    重扫
                  </button>
                  {!tailnet && (
                    <button
                      type="button"
                      onClick={() => onFullScan(d)}
                      disabled={scanningActive}
                      data-testid={`device-fullscan-${d.id}`}
                      title="扫描此设备的全部 1-65535 端口（耗时较长，仅限局域网设备）"
                      className="flex items-center gap-1 rounded-lg border border-amber-300/25 bg-amber-400/10 px-2 py-1 text-[10.5px] text-amber-100 transition-colors hover:border-amber-300/50 hover:bg-amber-400/16 disabled:cursor-not-allowed disabled:opacity-45"
                    >
                      全端口扫描
                    </button>
                  )}
                </div>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}

/** Confirmation modal for the long-running full 1-65535 port scan of one LAN device. */
function FullScanDialog({
  device,
  deviceIps,
  disabled,
  onCancel,
  onConfirm,
}: {
  device: Device | null
  deviceIps: string
  disabled: boolean
  onCancel: () => void
  onConfirm: () => void
}) {
  useEffect(() => {
    if (!device) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onCancel()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [device, onCancel])

  if (!device) return null
  return (
    <div
      className="fixed inset-0 z-[900] flex items-center justify-center bg-black/60 p-4 backdrop-blur-sm"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onCancel()
      }}
      role="dialog"
      aria-modal="true"
      aria-label="确认全端口扫描"
      data-testid="fullscan-dialog"
    >
      <div className="glass-strong w-full max-w-[420px] rounded-2xl p-5 shadow-[0_24px_80px_-24px_rgba(0,0,0,0.9)]">
        <div className="flex items-center gap-2 text-[14px] font-semibold text-slate-100">
          <TriangleAlert size={16} className="text-amber-300" />
          确认全端口扫描
        </div>
        <div className="mt-2 text-[12.5px] leading-relaxed text-slate-300">
          将对 <span className="font-medium text-slate-100">{deviceTitle(device)}</span>
          {deviceIps ? `（${deviceIps}）` : ''} 的 <span className="font-mono text-amber-200">1–65535</span>{' '}
          全部 TCP 端口执行连接探测。
        </div>
        <ul className="mt-3 list-inside list-disc space-y-1 text-[11.5px] leading-relaxed text-slate-400">
          <li>全端口扫描耗时较长（通常数分钟，最长约 10 分钟自动停止）。</li>
          <li>同一时间只允许一个服务扫描任务；扫描期间其他重扫入口会暂时禁用。</li>
          <li>仅支持局域网（LAN）设备，结果会更新该设备的开放端口与服务目录。</li>
        </ul>
        <div className="mt-5 flex flex-wrap items-center justify-end gap-2">
          <button
            type="button"
            onClick={onCancel}
            data-testid="fullscan-cancel"
            className="rounded-xl px-3.5 py-2 text-[12.5px] text-slate-400 transition-colors hover:bg-white/[0.06] hover:text-slate-200"
          >
            取消
          </button>
          <button
            type="button"
            onClick={onConfirm}
            disabled={disabled}
            data-testid="fullscan-confirm"
            className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-amber-400 to-orange-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 transition-opacity hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-50"
          >
            <CheckCircle2 size={13} /> 开始全端口扫描
          </button>
        </div>
      </div>
    </div>
  )
}
