import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { AnimatePresence, motion } from 'framer-motion'
import {
  Activity,
  AlertTriangle,
  Check,
  ChevronRight,
  LoaderCircle,
  Play,
  RefreshCw,
  Router,
  Settings2,
  Waypoints,
  X,
} from 'lucide-react'
import {
  Area,
  Bar,
  CartesianGrid,
  ComposedChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'
import { ApiError, errorMessage, runHealthCheck, saveHealthTargets } from '../api/client'
import type {
  Device,
  HealthSeriesPoint,
  HealthSeriesResponse,
  HealthSummaryTarget,
  HealthTargetInfo,
  HealthTargetsResponse,
} from '../api/types'
import {
  queryKeys,
  useHealthSeriesQuery,
  useHealthSummaryQuery,
  useHealthTargetsQuery,
} from '../hooks/queries'
import { deviceTitle, isTailnet } from '../lib/deviceMeta'
import { CHART_COLORS, AXIS_TICK, makeTooltip, type TooltipRow } from '../lib/chartTheme'
import {
  fmtMs,
  fmtPct,
  healthStatusMeta,
  hhmm,
  mmddhhmm,
  normalizeTs,
  RANGE_LABELS,
  RANGES,
  type TimeRange,
} from '../lib/phase2'
import { useToast } from './Toast'
import { DnsSection } from './DnsSection'
import { SpeedSection } from './SpeedSection'
import { BackendNotReadyCard, isBackendNotReady } from './Phase2Common'

interface HealthViewProps {
  devices: Device[]
  demo: boolean
}

const RANGE_MS: Record<TimeRange, number> = {
  '1h': 3600_000,
  '6h': 6 * 3600_000,
  '24h': 24 * 3600_000,
  '7d': 7 * 24 * 3600_000,
}

// ---------------------------------------------------------------------------
// Main view
// ---------------------------------------------------------------------------

export function HealthView({ devices, demo }: HealthViewProps) {
  const toast = useToast()
  const queryClient = useQueryClient()
  const [range, setRange] = useState<TimeRange>('1h')
  const [selectedId, setSelectedId] = useState<number | null>(null)
  const [managerOpen, setManagerOpen] = useState(false)
  const [checkBusy, setCheckBusy] = useState(false)

  const targetsQuery = useHealthTargetsQuery()
  const summaryQuery = useHealthSummaryQuery(range)

  const targets = targetsQuery.data?.targets ?? []
  const summaryTargets = summaryQuery.data?.targets ?? []
  const maxTargets = targetsQuery.data?.max_targets ?? 8

  // Build a merged list: targets from /targets (config) enriched by summary,
  // falling back to summary-only entries if /targets is unavailable.
  const rows = useMemo<HealthSummaryTarget[]>(() => {
    const byId = new Map<number, HealthSummaryTarget>()
    for (const s of summaryTargets) byId.set(s.device_id, s)
    const out: HealthSummaryTarget[] = []
    for (const t of targets) {
      const s = byId.get(t.device_id)
      out.push({
        device_id: t.device_id,
        name: s?.name || t.name,
        ip: s?.ip || t.ip,
        is_gateway: s?.is_gateway ?? t.is_gateway,
        last_ts: s?.last_ts,
        last_rtt_ms: s?.last_rtt_ms,
        last_loss_pct: s?.last_loss_pct,
        avg_ms: s?.avg_ms,
        p95_ms: s?.p95_ms,
        loss_pct: s?.loss_pct,
        status: s?.status ?? 'unknown',
      })
    }
    if (out.length === 0) return summaryTargets
    // Include summary entries missing from /targets (e.g. gateway auto-added).
    const seen = new Set(out.map((r) => r.device_id))
    for (const s of summaryTargets) if (!seen.has(s.device_id)) out.push(s)
    return out
  }, [targets, summaryTargets])

  // Default/keep selection valid.
  useEffect(() => {
    if (rows.length === 0) {
      if (selectedId != null) setSelectedId(null)
      return
    }
    if (selectedId == null || !rows.some((r) => r.device_id === selectedId)) {
      const gw = rows.find((r) => r.is_gateway)
      setSelectedId((gw ?? rows[0]).device_id)
    }
  }, [rows, selectedId])

  const selected = rows.find((r) => r.device_id === selectedId) ?? null
  const seriesQuery = useHealthSeriesQuery(
    selected ? { deviceId: selected.device_id } : null,
    range,
  )

  const gatewayRow = rows.find((r) => r.is_gateway)
  const gatewayDown = gatewayRow?.status === 'down'

  const invalidate = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: queryKeys.healthTargets })
    void queryClient.invalidateQueries({ queryKey: ['health-summary'] })
    void queryClient.invalidateQueries({ queryKey: ['health-series'] })
  }, [queryClient])

  const handleCheck = async () => {
    if (checkBusy) return
    setCheckBusy(true)
    try {
      await runHealthCheck()
      toast.push('已触发一轮即时检测', 'info')
      // Backend runs asynchronously; refresh shortly after and again on SSE.
      window.setTimeout(invalidate, 1200)
      window.setTimeout(invalidate, 4000)
    } catch (err) {
      if (isBackendNotReady(err) || (err instanceof ApiError && err.status === 503)) {
        toast.push('健康监测后端尚未就绪', 'warn')
      } else {
        toast.push(err instanceof Error ? err.message : '触发检测失败', 'warn')
      }
    } finally {
      window.setTimeout(() => setCheckBusy(false), 800)
    }
  }

  const healthNotReady =
    summaryQuery.isError &&
    isBackendNotReady(summaryQuery.error) &&
    targetsQuery.isError &&
    isBackendNotReady(targetsQuery.error)

  return (
    <div className="flex h-full min-h-0 flex-col gap-3 overflow-y-auto pr-0.5 [&>*]:shrink-0" data-testid="health-view">
      {/* Header */}
      <div className="glass flex flex-wrap items-center gap-3 rounded-2xl px-4 py-3">
        <div className="flex min-w-0 items-center gap-2.5">
          <span className="flex h-9 w-9 items-center justify-center rounded-xl border border-emerald-300/25 bg-emerald-400/10 text-emerald-200">
            <Activity size={17} />
          </span>
          <div className="min-w-0">
            <div className="text-[14px] font-semibold text-slate-100">网络健康</div>
            <div className="truncate text-[11px] text-slate-500">
              关键设备延迟 / 丢包监测 · DNS 解析 · 公网测速
            </div>
          </div>
        </div>
        <div className="ml-auto flex items-center gap-2">
          <button
            type="button"
            onClick={() => setManagerOpen(true)}
            disabled={demo}
            data-testid="health-manage-targets"
            className="flex items-center gap-1.5 rounded-xl border border-white/10 bg-white/[0.04] px-3 py-1.5 text-[12px] text-slate-200 transition-colors hover:border-cyan-300/40 hover:text-cyan-100 disabled:opacity-50"
          >
            <Settings2 size={13} /> 管理目标
          </button>
          <button
            type="button"
            onClick={() => void handleCheck()}
            disabled={checkBusy || demo}
            data-testid="health-check-now"
            className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-3 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-50"
          >
            {checkBusy ? <LoaderCircle size={13} className="animate-spin" /> : <Play size={13} />}
            {checkBusy ? '检测中…' : '立即检测'}
          </button>
        </div>
      </div>

      {/* Gateway down alert */}
      <AnimatePresence>
        {gatewayDown && (
          <motion.div
            initial={{ opacity: 0, y: -8, height: 0 }}
            animate={{ opacity: 1, y: 0, height: 'auto' }}
            exit={{ opacity: 0, y: -8, height: 0 }}
            data-testid="health-gateway-alert"
            className="flex items-center gap-2.5 overflow-hidden rounded-2xl border border-rose-400/45 bg-rose-500/15 px-4 py-2.5 text-[12.5px] text-rose-100 shadow-[0_0_30px_-10px_rgba(244,63,94,0.6)]"
            role="alert"
          >
            <AlertTriangle size={16} className="shrink-0 animate-pulse text-rose-300" />
            <span className="font-semibold">网关不可达</span>
            <span className="text-rose-200/85">
              {gatewayRow?.name || '网关'}（{gatewayRow?.ip}）最近一次探测失败 —— 当前网络可能已中断。
            </span>
          </motion.div>
        )}
      </AnimatePresence>

      {healthNotReady ? (
        <BackendNotReadyCard
          title="Phase 2 后端尚未就绪"
          text="健康监测接口（/api/metrics/health/*）当前不可用。更新并启用 Phase 2 后端后，此处会自动显示关键设备延迟与丢包曲线。"
          onRetry={() => {
            void targetsQuery.refetch()
            void summaryQuery.refetch()
          }}
          testId="health-not-ready"
        />
      ) : (
        <>
          <div className="grid min-h-0 grid-cols-1 gap-3 lg:grid-cols-[minmax(220px,260px)_minmax(0,1fr)] xl:grid-cols-[minmax(240px,290px)_minmax(0,1fr)]">
            {/* Targets list */}
            <div className="glass flex min-h-0 flex-col rounded-2xl p-3" data-testid="health-targets">
              <div className="mb-2 flex items-center justify-between px-0.5">
                <span className="text-[11.5px] font-semibold tracking-wide text-slate-400">关键设备</span>
                <span className="font-mono text-[10px] text-slate-600">
                  {rows.length}/{maxTargets}
                </span>
              </div>
              {targetsQuery.isLoading && targets.length === 0 ? (
                <div className="space-y-2">
                  {Array.from({ length: 3 }).map((_, i) => (
                    <div key={i} className="h-[68px] animate-pulse rounded-xl bg-white/[0.04]" />
                  ))}
                </div>
              ) : targetsQuery.isError && rows.length === 0 ? (
                <ErrorMini
                  title="目标列表不可用"
                  text={isBackendNotReady(targetsQuery.error) ? '后端尚未就绪 (404)' : errText(targetsQuery.error)}
                />
              ) : rows.length === 0 ? (
                <ErrorMini title="尚无监测目标" text="点击右上角「管理目标」选择要监测的 LAN 设备（网关会自动包含）。" />
              ) : (
                <div className="flex flex-col gap-1.5 overflow-y-auto">
                  {rows.map((r) => (
                    <TargetRow
                      key={r.device_id}
                      row={r}
                      selected={r.device_id === selectedId}
                      onSelect={() => setSelectedId(r.device_id)}
                      range={range}
                    />
                  ))}
                </div>
              )}
              {summaryQuery.isError && rows.length > 0 && (
                <div className="mt-2 rounded-lg border border-amber-300/20 bg-amber-400/10 px-2.5 py-1.5 text-[10.5px] leading-relaxed text-amber-200">
                  汇总数据刷新失败：{errText(summaryQuery.error)}
                </div>
              )}
            </div>

            {/* Chart */}
            <div className="glass flex min-h-[300px] min-w-0 flex-col rounded-2xl p-3.5" data-testid="health-chart-card">
              <ChartHeader
                selected={selected}
                range={range}
                onRange={setRange}
                refreshing={seriesQuery.isFetching || summaryQuery.isFetching}
                onRefresh={() => {
                  void seriesQuery.refetch()
                  void summaryQuery.refetch()
                }}
              />
              <HealthChart
                selected={selected}
                series={seriesQuery.data}
                loading={seriesQuery.isLoading}
                error={seriesQuery.error}
                range={range}
                onRetry={() => void seriesQuery.refetch()}
              />
            </div>
          </div>
        </>
      )}

      {/* DNS + speed */}
      <DnsSection demo={demo} />
      <SpeedSection demo={demo} />

      <TargetManagerModal
        open={managerOpen}
        onClose={() => setManagerOpen(false)}
        devices={devices}
        data={targetsQuery.data}
        maxTargets={maxTargets}
        visibleTargets={rows}
        onSaved={(res) => {
          queryClient.setQueryData(queryKeys.healthTargets, res)
          invalidate()
        }}
      />
    </div>
  )
}

function errText(err: unknown): string {
  if (!err) return ''
  if (err instanceof ApiError) return err.message || `HTTP ${err.status}`
  if (err instanceof Error) return err.message
  return String(err)
}

// ---------------------------------------------------------------------------
// Target row
// ---------------------------------------------------------------------------

function TargetRow({
  row,
  selected,
  onSelect,
  range,
}: {
  row: HealthSummaryTarget
  selected: boolean
  onSelect: () => void
  range: TimeRange
}) {
  const meta = healthStatusMeta(row.status)
  const live = !selected && row.status !== 'unknown'
  return (
    <button
      type="button"
      onClick={onSelect}
      data-testid="health-target-row"
      data-device-id={row.device_id}
      data-status={row.status ?? 'unknown'}
      aria-pressed={selected}
      className={[
        'group relative flex w-full items-center gap-2.5 rounded-xl border px-2.5 py-2 text-left transition-all',
        selected
          ? 'border-cyan-300/35 bg-cyan-400/[0.08] shadow-[0_0_24px_-12px_rgba(34,211,238,0.7)]'
          : 'border-white/6 bg-white/[0.025] hover:border-white/14 hover:bg-white/[0.05]',
      ].join(' ')}
    >
      {/* status dot with pulse */}
      <span className="relative flex h-3 w-3 shrink-0 items-center justify-center">
        {row.status !== 'unknown' && live && (
          <span
            className="absolute inline-flex h-full w-full animate-ping rounded-full opacity-50"
            style={{ background: meta.color }}
          />
        )}
        <span
          className="relative inline-flex h-2 w-2 rounded-full"
          style={{ background: meta.color, boxShadow: `0 0 8px ${meta.color}` }}
        />
      </span>
      <span className="min-w-0 flex-1">
        <span className="flex items-center gap-1.5">
          <span className="truncate text-[12.5px] font-medium text-slate-100">{row.name || `设备 #${row.device_id}`}</span>
          {row.is_gateway && (
            <span className="flex shrink-0 items-center gap-0.5 rounded bg-cyan-400/15 px-1 py-px text-[9px] text-cyan-200">
              <Router size={9} /> 网关
            </span>
          )}
        </span>
        <span className="mt-0.5 flex items-center gap-2 font-mono text-[10px] text-slate-500">
          <span>{row.ip || '—'}</span>
          <span className="text-[9.5px] text-slate-600">
            {RANGE_LABELS[range] ?? range}
          </span>
        </span>
        <span className="mt-1 grid grid-cols-3 gap-1 text-[10px]">
          <StatInline label="RTT" value={fmtMs(row.last_rtt_ms, 0)} />
          <StatInline label="丢包" value={fmtPct(row.last_loss_pct ?? row.loss_pct, 0)} />
          <StatInline label="p95" value={fmtMs(row.p95_ms, 0)} />
        </span>
      </span>
      <ChevronRight
        size={13}
        className={selected ? 'shrink-0 text-cyan-300' : 'shrink-0 text-slate-600 group-hover:text-slate-400'}
      />
    </button>
  )
}

function StatInline({ label, value }: { label: string; value: string }) {
  return (
    <span className="min-w-0">
      <span className="block truncate text-[9px] text-slate-600">{label}</span>
      <span className="block truncate font-mono text-[10.5px] text-slate-300">{value}</span>
    </span>
  )
}

function ErrorMini({ title, text }: { title: string; text: string }) {
  return (
    <div className="rounded-xl border border-white/8 bg-white/[0.025] px-3 py-4 text-center">
      <div className="text-[12px] font-medium text-slate-300">{title}</div>
      <div className="mt-1 text-[11px] leading-relaxed text-slate-500">{text}</div>
    </div>
  )
}

// ---------------------------------------------------------------------------
// Chart header + chart
// ---------------------------------------------------------------------------

function ChartHeader({
  selected,
  range,
  onRange,
  refreshing,
  onRefresh,
}: {
  selected: HealthSummaryTarget | null
  range: TimeRange
  onRange: (r: TimeRange) => void
  refreshing: boolean
  onRefresh: () => void
}) {
  const meta = healthStatusMeta(selected?.status)
  return (
    <div className="mb-2 flex flex-wrap items-center gap-2">
      <div className="flex min-w-0 items-center gap-2">
        <span
          className="relative flex h-2.5 w-2.5 shrink-0 rounded-full"
          style={{ background: meta.color, boxShadow: `0 0 10px ${meta.color}` }}
          title={meta.label}
        />
        <div className="min-w-0">
          <div className="flex items-center gap-1.5">
            <span className="truncate text-[13px] font-semibold text-slate-100" data-testid="health-chart-title">
              {selected ? selected.name || `设备 #${selected.device_id}` : '延迟曲线'}
            </span>
            {selected?.ip && <span className="font-mono text-[10.5px] text-slate-500">{selected.ip}</span>}
            {selected && (
              <span className="rounded bg-white/[0.05] px-1.5 py-px text-[9.5px]" style={{ color: meta.color }}>
                {meta.label}
              </span>
            )}
          </div>
        </div>
      </div>
      <div className="ml-auto flex items-center gap-2">
        <div className="flex items-center gap-0.5 rounded-lg border border-white/8 bg-white/[0.03] p-0.5" data-testid="health-range">
          {RANGES.map((r) => (
            <button
              key={r}
              type="button"
              onClick={() => onRange(r)}
              data-testid={`health-range-${r}`}
              aria-pressed={range === r}
              className={[
                'rounded-md px-2 py-0.5 text-[11px] transition-colors',
                range === r ? 'bg-cyan-400/18 text-cyan-100 ring-1 ring-cyan-300/35' : 'text-slate-400 hover:text-slate-200',
              ].join(' ')}
            >
              {r}
            </button>
          ))}
        </div>
        <button
          type="button"
          onClick={onRefresh}
          disabled={refreshing}
          aria-label="刷新曲线"
          title="刷新曲线"
          className="rounded-lg border border-white/8 bg-white/[0.03] p-1.5 text-slate-400 hover:border-cyan-300/35 hover:text-cyan-200 disabled:opacity-50"
        >
          <RefreshCw size={12} className={refreshing ? 'animate-spin' : ''} />
        </button>
      </div>
    </div>
  )
}

/** Normalized chart datum; loss is rendered in its own lower strip (never dual-axis). */
interface ChartDatum {
  ts: number
  t: string
  avg: number | null
  min: number | null
  max: number | null
  loss: number | null
  tcp: boolean
}

function HealthChart({
  selected,
  series,
  loading,
  error,
  range,
  onRetry,
}: {
  selected: HealthSummaryTarget | null
  series: HealthSeriesResponse | undefined
  loading: boolean
  error: unknown
  range: TimeRange
  onRetry: () => void
}) {
  const points = useMemo<HealthSeriesPoint[]>(() => series?.points ?? [], [series])
  const data = useMemo<ChartDatum[]>(() => {
    const nowMs = Date.now()
    const windowStart = Math.floor((nowMs - RANGE_MS[range]) / 1000)
    const sorted = [...points]
      .map((p) => ({ ...p, tsSec: normalizeTs(p.ts) ?? 0 }))
      .filter((p) => p.tsSec > 0)
      .sort((a, b) => a.tsSec - b.tsSec)
    const inRange = sorted.filter((p) => p.tsSec >= windowStart - 60)
    const list = inRange.length > 0 ? inRange : sorted
    return list.map((p) => {
      const avg = typeof p.rtt_avg_ms === 'number' && Number.isFinite(p.rtt_avg_ms) ? p.rtt_avg_ms : null
      const min = typeof p.rtt_min_ms === 'number' && Number.isFinite(p.rtt_min_ms) ? p.rtt_min_ms : null
      const max = typeof p.rtt_max_ms === 'number' && Number.isFinite(p.rtt_max_ms) ? p.rtt_max_ms : null
      const loss = typeof p.loss_pct === 'number' && Number.isFinite(p.loss_pct) ? p.loss_pct : null
      const down = avg == null && (loss == null || loss >= 100)
      return {
        ts: p.tsSec,
        t: hhmm(p.tsSec),
        avg: down ? null : avg,
        min: down ? null : min,
        max: down ? null : max,
        loss: down ? 100 : loss,
        tcp: p.source === 'tcp',
      }
    })
  }, [points, range])

  const hasLoss = data.some((d) => (d.loss ?? 0) > 0)
  const hasMinMax = data.some((d) => d.min != null || d.max != null)
  const single = data.length === 1

  // Y domain: keep headroom so p95/hover bar doesn't clip; pad single values.
  const dom = useMemo(() => {
    const vals: number[] = []
    for (const d of data) {
      if (d.avg != null) vals.push(d.avg)
      if (d.min != null) vals.push(d.min)
      if (d.max != null) vals.push(d.max)
    }
    if (vals.length === 0) return { lo: 0, hi: 10 }
    const hi = Math.max(...vals)
    const lo = Math.min(...vals, 0)
    return { lo: Math.max(0, Math.floor(lo)), hi: Math.ceil(hi * 1.15) + 1 }
  }, [data])

  const s = series?.summary

  if (error && points.length === 0) {
    return (
      <ChartPlaceholder
        testId="health-chart-error"
        title="曲线数据不可用"
        text={
          isBackendNotReady(error) || (error instanceof ApiError && error.status === 503)
            ? 'Phase 2 后端尚未就绪，或健康监测服务暂不可用。'
            : errText(error)
        }
        onRetry={onRetry}
      />
    )
  }
  if (loading && points.length === 0) {
    return (
      <div className="flex flex-1 items-center justify-center" data-testid="health-chart-loading">
        <LoaderCircle size={20} className="animate-spin text-cyan-300/70" />
      </div>
    )
  }
  if (!selected) {
    return <ChartPlaceholder testId="health-chart-no-target" title="选择要查看的目标" text="从左侧关键设备列表中选择一个目标查看延迟曲线。" />
  }
  if (data.length === 0) {
    return (
      <ChartPlaceholder
        testId="health-chart-empty"
        title="正在采集，稍候…"
        text="尚无样本。健康监测会按间隔自动探测关键设备，首轮完成后曲线会出现在这里；也可点击「立即检测」。"
        onRetry={onRetry}
      />
    )
  }

  const tooltip = makeTooltip((raw) => {
    const d = raw as unknown as ChartDatum
    const rows: TooltipRow[] = [
      { label: '平均 RTT', value: d.avg != null ? fmtMs(d.avg) : '无响应', color: CHART_COLORS.avg },
    ]
    if (d.min != null) rows.push({ label: '最小 RTT', value: fmtMs(d.min), color: CHART_COLORS.min })
    if (d.max != null) rows.push({ label: '最大 RTT', value: fmtMs(d.max), color: CHART_COLORS.max })
    if (d.loss != null) rows.push({ label: '丢包率', value: fmtPct(d.loss, 0), color: d.loss > 0 ? CHART_COLORS.loss : undefined })
    if (d.tcp) rows.push({ label: '探测方式', value: 'TCP 回退' })
    return { title: mmddhhmm(d.ts), rows }
  })

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {/* Summary strip */}
      <div className="mb-2 grid grid-cols-2 gap-1.5 sm:grid-cols-3 lg:grid-cols-6" data-testid="health-summary">
        <SummaryChip label="平均" value={s?.avg_ms != null ? fmtMs(s.avg_ms) : avgOf(data.map((d) => d.avg))} />
        <SummaryChip label="最小" value={s?.min_ms != null ? fmtMs(s.min_ms) : minOf(data.map((d) => d.min))} />
        <SummaryChip label="最大" value={s?.max_ms != null ? fmtMs(s.max_ms) : maxOf(data.map((d) => d.max))} />
        <SummaryChip label="P95" value={s?.p95_ms != null ? fmtMs(s.p95_ms) : '—'} />
        <SummaryChip
          label="丢包率"
          value={s?.loss_pct != null ? fmtPct(s.loss_pct) : '—'}
          tone={(s?.loss_pct ?? 0) > 0 ? 'warn' : undefined}
        />
        <SummaryChip label="样本" value={String(s?.samples ?? data.length)} />
      </div>

      {/* Legend (only when >1 series) */}
      <div className="mb-1 flex flex-wrap items-center gap-x-3 gap-y-1 px-1 text-[10px] text-slate-400">
        <LegendDot color={CHART_COLORS.avg} label="平均 RTT (ms)" />
        {hasMinMax && <LegendDot color={CHART_COLORS.max} label="最大 RTT" dashed />}
        {hasMinMax && <LegendDot color={CHART_COLORS.min} label="最小 RTT" dashed />}
        {hasLoss && <LegendDot color={CHART_COLORS.loss} label="丢包 (下方)" />}
        {data.some((d) => d.tcp) && <span className="text-slate-500">◌ TCP 回退样本</span>}
        {single && <span className="text-amber-300/80">仅 1 个样本，等待下一轮采集</span>}
      </div>

      <div className="min-h-[170px] flex-1" data-testid="health-chart">
        <ResponsiveContainer width="100%" height="100%">
          <ComposedChart data={data} margin={{ top: 8, right: 10, left: -14, bottom: 0 }}>
            <defs>
              <linearGradient id="healthAvgFill" x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stopColor={CHART_COLORS.avg} stopOpacity={0.38} />
                <stop offset="100%" stopColor={CHART_COLORS.avg} stopOpacity={0.02} />
              </linearGradient>
            </defs>
            <CartesianGrid stroke={CHART_COLORS.grid} vertical={false} />
            <XAxis
              dataKey="t"
              tick={AXIS_TICK}
              tickLine={false}
              axisLine={{ stroke: CHART_COLORS.grid }}
              minTickGap={36}
              interval="preserveStartEnd"
            />
            <YAxis
              yAxisId="rtt"
              domain={[dom.lo, dom.hi]}
              tick={AXIS_TICK}
              tickLine={false}
              axisLine={false}
              width={46}
              unit=" ms"
              allowDecimals={false}
            />
            {hasLoss && (
              <YAxis yAxisId="loss" orientation="right" domain={[0, 100]} hide />
            )}
            <Tooltip content={tooltip} cursor={{ stroke: 'rgb(148 163 184 / 0.3)', strokeDasharray: '3 3' }} />
            {hasLoss && (
              <Bar
                yAxisId="loss"
                dataKey="loss"
                name="丢包"
                barSize={4}
                fill={CHART_COLORS.loss}
                fillOpacity={0.45}
                radius={[2, 2, 0, 0]}
                isAnimationActive={false}
              />
            )}
            {hasMinMax && (
              <Area
                yAxisId="rtt"
                type="monotone"
                dataKey="max"
                name="最大 RTT"
                stroke={CHART_COLORS.max}
                strokeWidth={1}
                strokeDasharray="4 3"
                strokeOpacity={0.85}
                fill={CHART_COLORS.max}
                fillOpacity={0.06}
                connectNulls={false}
                isAnimationActive={false}
                activeDot={false}
              />
            )}
            {hasMinMax && (
              <Area
                yAxisId="rtt"
                type="monotone"
                dataKey="min"
                name="最小 RTT"
                stroke={CHART_COLORS.min}
                strokeWidth={1}
                strokeDasharray="4 3"
                strokeOpacity={0.85}
                fill="none"
                connectNulls={false}
                isAnimationActive={false}
                activeDot={false}
              />
            )}
            <Area
              yAxisId="rtt"
              type="monotone"
              dataKey="avg"
              name="平均 RTT"
              stroke={CHART_COLORS.avg}
              strokeWidth={2}
              fill="url(#healthAvgFill)"
              connectNulls={false}
              isAnimationActive={false}
              dot={(props: { cx?: number; cy?: number; payload?: ChartDatum; index?: number }) => {
                const { cx, cy, payload, index } = props
                if (cx == null || cy == null || !payload) return <g key={`d-${index}`} />
                if (payload.tcp) {
                  return (
                    <circle
                      key={`tcp-${index}`}
                      cx={cx}
                      cy={cy}
                      r={4}
                      fill="rgb(7 11 20)"
                      stroke={CHART_COLORS.avg}
                      strokeWidth={1.75}
                    />
                  )
                }
                return <g key={`d-${index}`} />
              }}
              activeDot={{ r: 4.5, stroke: 'rgb(7 11 20)', strokeWidth: 2, fill: CHART_COLORS.avg }}
            />
          </ComposedChart>
        </ResponsiveContainer>
      </div>
    </div>
  )
}

function SummaryChip({ label, value, tone }: { label: string; value: string; tone?: 'warn' }) {
  return (
    <div className="rounded-lg border border-white/6 bg-white/[0.025] px-2 py-1">
      <div className="text-[9.5px] text-slate-500">{label}</div>
      <div className={['truncate font-mono text-[11.5px]', tone === 'warn' ? 'text-amber-300' : 'text-slate-100'].join(' ')}>
        {value}
      </div>
    </div>
  )
}

function LegendDot({ color, label, dashed }: { color: string; label: string; dashed?: boolean }) {
  return (
    <span className="flex items-center gap-1.5">
      <span
        className="inline-block h-0 w-4 border-t-2"
        style={{ borderColor: color, borderStyle: dashed ? 'dashed' : 'solid' }}
      />
      {label}
    </span>
  )
}

function ChartPlaceholder({
  title,
  text,
  onRetry,
  testId,
}: {
  title: string
  text: string
  onRetry?: () => void
  testId?: string
}) {
  return (
    <div className="flex flex-1 flex-col items-center justify-center gap-2 py-8 text-center" data-testid={testId}>
      <div className="flex h-11 w-11 items-center justify-center rounded-full border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
        <Activity size={20} />
      </div>
      <div className="text-[13px] font-semibold text-slate-200">{title}</div>
      <div className="max-w-[380px] text-[11.5px] leading-relaxed text-slate-500">{text}</div>
      {onRetry && (
        <button
          type="button"
          onClick={onRetry}
          className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-3 py-1.5 text-[11.5px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
        >
          <RefreshCw size={12} /> 重试
        </button>
      )}
    </div>
  )
}

function avgOf(vals: (number | null)[]): string {
  const v = vals.filter((x): x is number => x != null)
  if (v.length === 0) return '—'
  return fmtMs(v.reduce((a, b) => a + b, 0) / v.length)
}
function minOf(vals: (number | null)[]): string {
  const v = vals.filter((x): x is number => x != null)
  return v.length ? fmtMs(Math.min(...v)) : '—'
}
function maxOf(vals: (number | null)[]): string {
  const v = vals.filter((x): x is number => x != null)
  return v.length ? fmtMs(Math.max(...v)) : '—'
}

// ---------------------------------------------------------------------------
// Target manager modal
// ---------------------------------------------------------------------------

function TargetManagerModal({
  open,
  onClose,
  devices,
  data,
  maxTargets,
  visibleTargets,
  onSaved,
}: {
  open: boolean
  onClose: () => void
  devices: Device[]
  data: HealthTargetsResponse | undefined
  maxTargets: number
  visibleTargets: HealthSummaryTarget[]
  onSaved: (res: HealthTargetsResponse) => void
}) {
  const toast = useToast()
  const [checked, setChecked] = useState<Set<number>>(new Set())
  const [error, setError] = useState<string | null>(null)
  const [initError, setInitError] = useState<string | null>(null)
  const initLoadedRef = useRef(false)

  // LAN devices only; gateway is pinned on. Devices list is the union of the
  // current /targets payload and the /api/devices list (for names).
  const lanDevices = useMemo(() => {
    const map = new Map<number, { id: number; name: string; ip: string; is_gateway: boolean }>()
    for (const d of devices) {
      if (isTailnet(d)) continue
      map.set(d.id, { id: d.id, name: deviceTitle(d), ip: d.ip, is_gateway: d.is_gateway })
    }
    for (const t of data?.targets ?? []) {
      if (isTailnet(t) || (t.network && t.network !== 'lan')) continue
      if (!map.has(t.device_id)) {
        map.set(t.device_id, { id: t.device_id, name: t.name || `设备 #${t.device_id}`, ip: t.ip, is_gateway: t.is_gateway })
      }
      if (t.is_gateway) {
        const cur = map.get(t.device_id)!
        cur.is_gateway = true
      }
    }
    for (const v of visibleTargets) {
      if ((v as HealthTargetInfo & { network?: string }).network === 'tailnet') continue
      if (!map.has(v.device_id)) {
        map.set(v.device_id, { id: v.device_id, name: v.name || `设备 #${v.device_id}`, ip: v.ip, is_gateway: v.is_gateway })
      }
    }
    return [...map.values()].sort((a, b) => Number(b.is_gateway) - Number(a.is_gateway) || a.ip.localeCompare(b.ip, undefined, { numeric: true }))
  }, [devices, data, visibleTargets])

  const gatewayIds = useMemo(
    () => new Set(lanDevices.filter((d) => d.is_gateway).map((d) => d.id)),
    [lanDevices],
  )

  useEffect(() => {
    if (!open) {
      initLoadedRef.current = false
      return
    }
    setError(null)
    setInitError(null)
    if (data) {
      initLoadedRef.current = true
      const ids = new Set<number>()
      for (const t of data.targets) ids.add(t.device_id)
      for (const g of gatewayIds) ids.add(g)
      setChecked(ids)
    } else {
      // No /targets payload yet (loading, 404 or 503): start from gateway only
      // and sync once the payload arrives.
      setChecked(new Set(gatewayIds))
    }
  }, [open, data, gatewayIds])

  useEffect(() => {
    if (!open) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [open, onClose])

  const mutation = useMutation({
    mutationFn: (ids: number[]) => saveHealthTargets(ids),
    onSuccess: (res) => {
      onSaved(res)
      const n = res.targets?.length ?? checked.size
      toast.push(`已保存监测目标（${n} 台）`, 'success')
      onClose()
    },
    onError: (err) => {
      if (err instanceof ApiError && err.status === 400) {
        setError(errorMessage(err.body, err.message) || err.message)
      } else if (isBackendNotReady(err)) {
        setError('Phase 2 后端尚未就绪（404），保存目标不可用。')
      } else if (err instanceof ApiError && err.status === 503) {
        setError(`健康监测服务暂不可用（503）：${err.message}`)
      } else {
        setError(err instanceof Error ? err.message : '保存失败')
      }
    },
  })

  if (!open) return null

  const toggle = (id: number) => {
    if (gatewayIds.has(id)) return
    setError(null)
    setChecked((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  const atLimit = checked.size >= maxTargets
  const gatewayAutoLabel = gatewayIds.size > 0

  return (
    <div
      className="fixed inset-0 z-[900] flex items-center justify-center bg-black/60 p-4 backdrop-blur-sm"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
      role="dialog"
      aria-modal="true"
      aria-label="管理健康监测目标"
      data-testid="health-targets-modal"
    >
      <motion.div
        initial={{ opacity: 0, scale: 0.96, y: 8 }}
        animate={{ opacity: 1, scale: 1, y: 0 }}
        className="glass-strong flex max-h-[calc(100dvh-1rem)] w-full max-w-[min(520px,calc(100vw-1rem))] flex-col rounded-2xl"
      >
        <div className="flex items-center gap-2 border-b border-white/8 px-5 py-3.5">
          <Settings2 size={15} className="text-cyan-300" />
          <div className="text-[14px] font-semibold text-slate-100">管理监测目标</div>
          <span className="ml-auto font-mono text-[11px] text-slate-500" data-testid="health-targets-count">
            已选 {checked.size} / {maxTargets}
          </span>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭"
            className="rounded-lg p-1 text-slate-500 hover:bg-white/[0.06] hover:text-slate-200"
          >
            <X size={15} />
          </button>
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto px-5 py-3">
          <div className="mb-2 text-[11px] leading-relaxed text-slate-500">
            选择要进行延迟 / 丢包监测的局域网设备。网关始终自动包含{gatewayAutoLabel ? '（已固定勾选）' : ''}；Tailscale 节点不支持 ICMP 探测，不在此列出。
            {atLimit && <span className="ml-1 text-amber-300/90">已达上限 {maxTargets} 台，取消勾选后才能新增。</span>}
          </div>
          {initError && (
            <div className="mb-2 rounded-lg border border-rose-400/30 bg-rose-500/10 px-3 py-2 text-[11.5px] text-rose-200">
              {initError}
            </div>
          )}
          {!data && (
            <div className="mb-2 rounded-lg border border-white/8 bg-white/[0.03] px-3 py-2 text-[11px] text-slate-400">
              尚未读取到当前目标列表：保存会以所选设备为准覆盖后端配置。
            </div>
          )}
          {lanDevices.length === 0 ? (
            <div className="rounded-xl border border-white/8 bg-white/[0.025] px-3 py-5 text-center text-[12px] text-slate-500">
              尚无局域网设备可供选择。
            </div>
          ) : (
            <ul className="flex flex-col gap-1" data-testid="health-targets-options">
              {lanDevices.map((d) => {
                const isGw = gatewayIds.has(d.id) || d.is_gateway
                const on = checked.has(d.id) || isGw
                const locked = isGw || (!on && atLimit)
                return (
                  <li key={d.id}>
                    <label
                      className={[
                        'flex cursor-pointer items-center gap-2.5 rounded-xl border px-3 py-2 transition-colors',
                        on ? 'border-cyan-300/30 bg-cyan-400/[0.06]' : 'border-white/6 bg-white/[0.02] hover:bg-white/[0.04]',
                        locked && !isGw ? 'cursor-not-allowed opacity-45' : '',
                      ].join(' ')}
                      data-testid="health-target-option"
                      data-device-id={d.id}
                    >
                      <input
                        type="checkbox"
                        checked={on}
                        disabled={locked}
                        onChange={() => toggle(d.id)}
                        className="h-3.5 w-3.5 accent-cyan-400"
                      />
                      <span className="min-w-0 flex-1">
                        <span className="flex items-center gap-1.5">
                          <span className="truncate text-[12.5px] text-slate-100">{d.name}</span>
                          {isGw && (
                            <span className="flex shrink-0 items-center gap-0.5 rounded bg-cyan-400/15 px-1 py-px text-[9px] text-cyan-200">
                              <Router size={9} /> 网关 · 固定
                            </span>
                          )}
                        </span>
                        <span className="font-mono text-[10.5px] text-slate-500">{d.ip || '无 IP'}</span>
                      </span>
                      {on && <Check size={14} className="shrink-0 text-cyan-300" />}
                    </label>
                  </li>
                )
              })}
            </ul>
          )}
          <div className="mt-2 flex items-center gap-1.5 text-[10.5px] text-slate-600">
            <Waypoints size={11} /> Tailscale 节点已过滤（不支持 ICMP 延迟探测）
          </div>
        </div>

        {error && (
          <div
            className="mx-5 mb-2 flex items-start gap-2 rounded-xl border border-rose-400/35 bg-rose-500/12 px-3 py-2 text-[11.5px] leading-relaxed text-rose-200"
            data-testid="health-targets-error"
            role="alert"
          >
            <AlertTriangle size={13} className="mt-0.5 shrink-0" />
            <span>{error}</span>
          </div>
        )}

        <div className="flex items-center justify-end gap-2 border-t border-white/8 px-5 py-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded-xl px-3.5 py-2 text-[12.5px] text-slate-400 hover:bg-white/[0.06] hover:text-slate-200"
          >
            取消
          </button>
          <button
            type="button"
            onClick={() => mutation.mutate([...checked])}
            disabled={mutation.isPending || checked.size === 0}
            data-testid="health-targets-save"
            className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-50"
          >
            {mutation.isPending && <LoaderCircle size={13} className="animate-spin" />}
            {mutation.isPending ? '保存中…' : '保存目标'}
          </button>
        </div>
      </motion.div>
    </div>
  )
}
