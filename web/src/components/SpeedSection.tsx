import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Bar,
  BarChart,
  CartesianGrid,
  Cell,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'
import {
  AlertTriangle,
  ArrowDownToLine,
  ArrowUpToLine,
  Gauge,
  LoaderCircle,
  Play,
  RefreshCw,
  Timer,
} from 'lucide-react'
import { ApiError, startSpeedTest } from '../api/client'
import type { SpeedMetricsResponse, SpeedPoint } from '../api/types'
import { useSpeedMetricsQuery } from '../hooks/queries'
import { AXIS_TICK, CHART_COLORS, makeTooltip, type TooltipRow } from '../lib/chartTheme'
import {
  fmtBytes,
  fmtMbps,
  fmtMs,
  hhmm,
  mmddhhmm,
  normalizeTs,
  RANGE_LABELS,
  SPEED_RANGES,
  type SpeedRange,
} from '../lib/phase2'
import { BackendNotReadyCard, isBackendNotReady, isBackendUnavailable, phase2ErrorText } from './Phase2Common'
import { useToast } from './Toast'

interface SpeedDatum {
  ts: number
  t: string
  mbps: number | null
  fail: number | null
  ok: boolean
  ttfb_ms: number | null
  duration_ms: number | null
  bytes: number | null
  error?: string
  /** Upload speed (Mbps) for successful upload samples, else null. */
  up: number | null
  /** Upload failure marker bar (same top-of-scale convention as `fail`). */
  upFail: number | null
  /** Three-state upload result: ok / fail (with up_error) / none (not measured). */
  upState: 'ok' | 'fail' | 'none'
  upError?: string
  up_duration_ms: number | null
  up_bytes: number | null
  up_ttfb_ms: number | null
}

/** True when a sample carries any upload-related field (new backend). */
function hasUpFields(p: SpeedPoint | null | undefined): boolean {
  if (!p) return false
  return (
    p.up_ok !== undefined ||
    p.up_mbps !== undefined ||
    p.up_bytes !== undefined ||
    p.up_duration_ms !== undefined ||
    p.up_ttfb_ms !== undefined ||
    p.up_error !== undefined
  )
}

/** Classify a sample's upload result according to the backend contract. */
export function upStateOf(p: SpeedPoint | null | undefined): 'ok' | 'fail' | 'none' {
  if (!p) return 'none'
  if (p.up_ok === true && typeof p.up_mbps === 'number' && Number.isFinite(p.up_mbps)) return 'ok'
  // Failed = up_ok === false with a non-empty up_error; everything else is "not measured".
  if (p.up_ok === false && typeof p.up_error === 'string' && p.up_error.trim() !== '') return 'fail'
  return 'none'
}

function toSpeedData(series: SpeedPoint[]): SpeedDatum[] {
  const sorted = [...series]
    .map((p) => ({ ...p, tsSec: normalizeTs(p.ts) ?? 0 }))
    .filter((p) => p.tsSec > 0)
    .sort((a, b) => a.tsSec - b.tsSec)
  const upVal = (p: SpeedPoint) =>
    upStateOf(p) === 'ok' && typeof p.up_mbps === 'number' && Number.isFinite(p.up_mbps) ? p.up_mbps : 0
  const maxOk = Math.max(
    1,
    ...sorted.map((p) => {
      const down = p.ok && typeof p.mbps === 'number' && Number.isFinite(p.mbps) ? p.mbps : 0
      return Math.max(down, upVal(p))
    }),
  )
  return sorted.map((p) => {
    const mbps = p.ok && typeof p.mbps === 'number' && Number.isFinite(p.mbps) ? p.mbps : null
    const upState = upStateOf(p)
    const up = upState === 'ok' && typeof p.up_mbps === 'number' ? p.up_mbps : null
    return {
      ts: p.tsSec,
      t: hhmm(p.tsSec),
      mbps,
      fail: p.ok ? null : maxOk,
      ok: p.ok,
      ttfb_ms: p.ttfb_ms ?? null,
      duration_ms: p.duration_ms ?? null,
      bytes: p.bytes ?? null,
      error: p.error,
      up,
      upFail: upState === 'fail' ? maxOk : null,
      upState,
      upError: typeof p.up_error === 'string' && p.up_error ? p.up_error : undefined,
      up_duration_ms: p.up_duration_ms ?? null,
      up_bytes: p.up_bytes ?? null,
      up_ttfb_ms: p.up_ttfb_ms ?? null,
    }
  })
}

/** Upload summary values of 0/missing mean "no successful upload sample" -> "—". */
function fmtUpSummary(v: number | null | undefined): string {
  return typeof v === 'number' && Number.isFinite(v) && v > 0 ? fmtMbps(v) : '—'
}

export function SpeedSection({ demo }: { demo: boolean }) {
  const toast = useToast()
  const queryClient = useQueryClient()
  const [range, setRange] = useState<SpeedRange>('7d')
  const [waiting, setWaiting] = useState(false)
  const [localError, setLocalError] = useState<string | null>(null)
  const waitTimer = useRef<number | undefined>(undefined)
  const waitStart = useRef<number>(0)

  const query = useSpeedMetricsQuery(range)
  const data: SpeedMetricsResponse | undefined = query.data
  const running = Boolean(data?.running) || waiting
  const notReady = query.isError && (isBackendNotReady(query.error) || isBackendUnavailable(query.error))

  const invalidate = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: ['speed-metrics'] })
  }, [queryClient])

  // Poll while a test is running (SSE `metrics` also triggers invalidate).
  useEffect(() => {
    if (!running) return
    const id = window.setInterval(invalidate, 2500)
    return () => window.clearInterval(id)
  }, [running, invalidate])

  // Stop "waiting" once a fresh response (fetched after the test started)
  // reports running=false — regardless of how the backend stamps last_run_at.
  useEffect(() => {
    if (!waiting) return
    const fetchedAfterStart = query.dataUpdatedAt >= waitStart.current - 500
    const done = data && data.running !== true && fetchedAfterStart
    if (done) {
      setWaiting(false)
      setLocalError(null)
      if (waitTimer.current) {
        window.clearTimeout(waitTimer.current)
        waitTimer.current = undefined
      }
    }
  }, [waiting, data, query.dataUpdatedAt])

  useEffect(() => {
    return () => {
      if (waitTimer.current) window.clearTimeout(waitTimer.current)
    }
  }, [])

  const mutation = useMutation({
    mutationFn: () => startSpeedTest(),
    onSuccess: () => {
      setLocalError(null)
      setWaiting(true)
      waitStart.current = Date.now()
      invalidate()
      if (waitTimer.current) window.clearTimeout(waitTimer.current)
      // Give up waiting after ~60s (upload adds time; the server may still finish later; SSE/refetch will update).
      waitTimer.current = window.setTimeout(() => {
        setWaiting(false)
        invalidate()
      }, 60_000)
    },
    onError: (err) => {
      if (err instanceof ApiError && err.status === 409) {
        const msg = err.message || '测速进行中'
        setLocalError(msg)
        toast.push(msg, 'warn')
        setWaiting(true)
        waitStart.current = Date.now()
        invalidate()
        return
      }
      if (isBackendNotReady(err) || isBackendUnavailable(err)) {
        const msg = '测速后端尚未就绪'
        setLocalError(msg)
        toast.push(msg, 'warn')
        return
      }
      const msg = err instanceof Error ? err.message : '测速启动失败'
      setLocalError(msg)
      toast.push(msg, 'warn')
    },
  })

  const series = useMemo(() => data?.series ?? [], [data])
  const chartData = useMemo(() => toSpeedData(series), [series])
  const points = chartData.filter((d) => d.ok && d.mbps != null)
  // `latest` is null when there are no samples at all; `series` may still hold
  // samples in the selected range when latest belongs outside it. Matches the
  // real backend: latest includes failed samples (ok=false, mbps=0).
  const latest = data?.latest ?? null
  const latestLive = latest ? { ...latest, ts: normalizeTs(latest.ts) ?? latest.ts } : null
  const summary = data?.summary
  // New backend (upload-aware) exposes up_* fields on samples and/or upload_url.
  // Old backends omit them entirely — hide every upload UI piece in that case.
  const showUpload = hasUpFields(latest) || series.some(hasUpFields) || data?.upload_url !== undefined
  const showUpSummary =
    showUpload &&
    !!summary &&
    (summary.up_avg_mbps !== undefined ||
      summary.up_max_mbps !== undefined ||
      summary.up_min_mbps !== undefined ||
      summary.up_samples !== undefined)
  const upOkPoints = chartData.filter((d) => d.upState === 'ok')
  const upState = upStateOf(latest)
  const uploadUnconfigured = showUpload && data?.upload_url === ''

  const tooltip = makeTooltip((raw) => {
    const d = raw as unknown as SpeedDatum
    const rows: TooltipRow[] = []
    if (!d.ok) {
      rows.push({ label: '下载', value: '测速失败', color: CHART_COLORS.loss })
    } else {
      rows.push({ label: '下载速度', value: `${fmtMbps(d.mbps)} Mbps`, color: CHART_COLORS.speed })
    }
    if (showUpload) {
      if (d.upState === 'ok') {
        rows.push({ label: '上传速度', value: `${fmtMbps(d.up)} Mbps`, color: CHART_COLORS.speedUp })
        if (d.up_duration_ms != null) rows.push({ label: '上传耗时', value: fmtMs(d.up_duration_ms, 0) })
        if (d.up_bytes != null) rows.push({ label: '上传数据量', value: fmtBytes(d.up_bytes) })
      } else if (d.upState === 'fail') {
        rows.push({ label: '上传', value: '失败', color: CHART_COLORS.speedUpFail })
      } else {
        rows.push({ label: '上传', value: '未测' })
      }
    }
    if (d.ok) {
      if (d.ttfb_ms != null) rows.push({ label: 'TTFB', value: fmtMs(d.ttfb_ms, 0) })
      if (d.duration_ms != null) rows.push({ label: '耗时', value: fmtMs(d.duration_ms, 0) })
      if (d.bytes != null) rows.push({ label: '数据量', value: fmtBytes(d.bytes) })
    }
    const footer =
      (!d.ok && d.error) || (d.upState === 'fail' && d.upError) || undefined
    return { title: mmddhhmm(d.ts), rows, footer }
  })

  const yMax = Math.max(1, ...chartData.map((d) => Math.max(d.mbps ?? 0, d.fail ?? 0, d.up ?? 0, d.upFail ?? 0)))
  const single = chartData.length === 1

  return (
    <section className="glass rounded-2xl p-3.5" data-testid="speed-section">
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-violet-300/25 bg-violet-400/10 text-violet-200">
          <Gauge size={15} />
        </span>
        <div className="min-w-0">
          <div className="text-[13px] font-semibold text-slate-100">公网测速</div>
          <div className="truncate text-[10.5px] text-slate-500">
            定时下载/上传测速（每 30 分钟自动，或手动触发）
            {data?.url ? ` · ${data.url}` : ''}
            {uploadUnconfigured ? ' · 上传测速未配置' : ''}
          </div>
        </div>
        <div className="ml-auto flex flex-wrap items-center gap-2">
          <div className="flex items-center gap-0.5 rounded-lg border border-white/8 bg-white/[0.03] p-0.5" data-testid="speed-range">
            {SPEED_RANGES.map((r) => (
              <button
                key={r}
                type="button"
                onClick={() => setRange(r)}
                data-testid={`speed-range-${r}`}
                aria-pressed={range === r}
                className={[
                  'rounded-md px-2 py-0.5 text-[11px] transition-colors',
                  range === r ? 'bg-violet-400/20 text-violet-100 ring-1 ring-violet-300/35' : 'text-slate-400 hover:text-slate-200',
                ].join(' ')}
              >
                {r}
              </button>
            ))}
          </div>
          <button
            type="button"
            onClick={() => mutation.mutate()}
            disabled={mutation.isPending || demo}
            data-testid="speed-test-now"
            className={[
              'flex items-center gap-1.5 rounded-xl px-3 py-1.5 text-[12px] font-semibold transition-all disabled:opacity-50',
              running && !mutation.isPending
                ? 'border border-violet-300/35 bg-violet-400/15 text-violet-100'
                : 'bg-gradient-to-r from-violet-400 to-fuchsia-500 text-slate-950 hover:opacity-90',
            ].join(' ')}
          >
            {mutation.isPending || running ? (
              <LoaderCircle size={13} className="animate-spin" />
            ) : (
              <Play size={13} />
            )}
            {mutation.isPending ? '提交中…' : running ? '测速中…' : '立即测速'}
          </button>
          <button
            type="button"
            onClick={() => void query.refetch()}
            disabled={query.isFetching}
            aria-label="刷新测速数据"
            title="刷新测速数据"
            className="rounded-lg border border-white/8 bg-white/[0.03] p-1.5 text-slate-400 hover:border-violet-300/35 hover:text-violet-200 disabled:opacity-50"
          >
            <RefreshCw size={12} className={query.isFetching ? 'animate-spin' : ''} />
          </button>
        </div>
      </div>

      {(localError || data?.last_error) && (
        <div
          className="mb-2 flex items-center gap-2 rounded-xl border border-amber-300/25 bg-amber-400/[0.08] px-3 py-1.5 text-[11.5px] text-amber-100"
          data-testid="speed-error"
        >
          <AlertTriangle size={13} className="shrink-0" />
          <span className="min-w-0 flex-1 truncate" title={localError ?? data?.last_error}>
            {localError ?? `最近错误：${data?.last_error}`}
          </span>
        </div>
      )}

      {uploadUnconfigured && series.length > 0 && (
        <div
          className="mb-2 flex items-center gap-2 rounded-xl border border-white/8 bg-white/[0.03] px-3 py-1.5 text-[11px] text-slate-400"
          data-testid="speed-upload-unconfigured"
        >
          <AlertTriangle size={13} className="shrink-0 text-amber-300/80" />
          <span className="min-w-0 flex-1 truncate">上传测速未配置（仅测下载）</span>
        </div>
      )}

      {query.isLoading ? (
        <div className="grid grid-cols-2 gap-2 lg:grid-cols-4">
          {Array.from({ length: 4 }).map((_, i) => (
            <div key={i} className="h-[76px] animate-pulse rounded-xl bg-white/[0.04]" />
          ))}
        </div>
      ) : notReady ? (
        <BackendNotReadyCard
          title="测速后端尚未就绪"
          text={phase2ErrorText(query.error)}
          onRetry={() => void query.refetch()}
          testId="speed-not-ready"
        />
      ) : query.isError ? (
        <BackendNotReadyCard
          title="读取测速数据失败"
          text={phase2ErrorText(query.error)}
          onRetry={() => void query.refetch()}
          testId="speed-error-card"
          tone="error"
        />
      ) : series.length === 0 ? (
        <div className="rounded-xl border border-white/8 bg-white/[0.025] px-3 py-6 text-center text-[12px] text-slate-500" data-testid="speed-empty">
          {running
            ? '测速进行中，完成后结果会显示在这里…'
            : '尚无测速记录（每 30 分钟自动测速，或手动点击「立即测速」）。'}
        </div>
      ) : (
        <div className="flex flex-col gap-3">
          {/* Headline tiles */}
          <div
            className={[
              'grid grid-cols-2 gap-2',
              showUpload ? 'sm:grid-cols-3 lg:grid-cols-5' : 'lg:grid-cols-4',
            ].join(' ')}
            data-testid="speed-tiles"
          >
            <SpeedTile
              icon={<ArrowDownToLine size={13} />}
              label="最近下载"
              value={latest?.ok && latest?.mbps != null ? fmtMbps(latest.mbps) : latest ? '失败' : '—'}
              unit={latest?.ok && latest?.mbps != null ? 'Mbps' : undefined}
              sub={latestLive?.ts ? mmddhhmm(latestLive.ts) : undefined}
              hero
              bad={latest ? !latest.ok : false}
            />
            {showUpload && (
              <SpeedTile
                icon={<ArrowUpToLine size={13} />}
                label="最近上传"
                testId="speed-latest-upload"
                value={upState === 'ok' ? fmtMbps(latest?.up_mbps) : upState === 'fail' ? '失败' : '未测'}
                unit={upState === 'ok' ? 'Mbps' : undefined}
                sub={
                  upState === 'ok'
                    ? [
                        latestLive?.ts ? mmddhhmm(latestLive.ts) : '',
                        latest?.up_duration_ms != null ? fmtMs(latest.up_duration_ms, 0) : '',
                        latest?.up_bytes != null ? fmtBytes(latest.up_bytes) : '',
                      ]
                        .filter(Boolean)
                        .join(' · ')
                    : upState === 'fail'
                      ? latest?.up_error || '上传测速失败'
                      : uploadUnconfigured
                        ? '上传测速未配置'
                        : '旧样本或未测上传'
                }
                hint={upState === 'fail' ? latest?.up_error : undefined}
                hero
                tone="upload"
                bad={upState === 'fail'}
                warn={upState === 'none'}
              />
            )}
            <SpeedTile
              icon={<Timer size={13} />}
              label="TTFB"
              value={latest?.ttfb_ms != null ? fmtMs(latest.ttfb_ms, 0) : '—'}
              sub="首字节时间"
            />
            <SpeedTile
              icon={<Timer size={13} />}
              label="耗时"
              value={latest?.duration_ms != null ? fmtMs(latest.duration_ms, 0) : '—'}
              sub="下载总时长"
            />
            <SpeedTile
              icon={<ArrowDownToLine size={13} />}
              label="数据量"
              value={latest?.bytes != null ? fmtBytes(latest.bytes) : '—'}
              sub="本次下载字节"
            />
          </div>

          {/* Summary line */}
          {summary && (
            <div className="flex flex-wrap items-center gap-x-4 gap-y-1 px-0.5 text-[10.5px] text-slate-500" data-testid="speed-summary">
              <span>
                区间平均 <span className="font-mono text-slate-300">{summary.avg_mbps != null ? fmtMbps(summary.avg_mbps) : '—'} Mbps</span>
              </span>
              <span>
                最高 <span className="font-mono text-slate-300">{summary.max_mbps != null ? fmtMbps(summary.max_mbps) : '—'} Mbps</span>
              </span>
              <span>
                最低 <span className="font-mono text-slate-300">{summary.min_mbps != null ? fmtMbps(summary.min_mbps) : '—'} Mbps</span>
              </span>
              <span>
                样本 <span className="font-mono text-slate-300">{summary.samples ?? points.length}</span>
              </span>
              {showUpSummary && (
                <span
                  className="flex flex-wrap items-center gap-x-4 gap-y-1 border-l border-white/10 pl-4"
                  data-testid="speed-summary-upload"
                >
                  <span>
                    上行平均 <span className="font-mono text-teal-200/90">{fmtUpSummary(summary.up_avg_mbps)} Mbps</span>
                  </span>
                  <span>
                    上行最高 <span className="font-mono text-teal-200/90">{fmtUpSummary(summary.up_max_mbps)} Mbps</span>
                  </span>
                  <span>
                    上行最低 <span className="font-mono text-teal-200/90">{fmtUpSummary(summary.up_min_mbps)} Mbps</span>
                  </span>
                  <span>
                    上行样本{' '}
                    <span className="font-mono text-teal-200/90">
                      {summary.up_samples ?? upOkPoints.length}
                    </span>
                  </span>
                </span>
              )}
              <span className="text-slate-600">{RANGE_LABELS[range] ?? range}</span>
            </div>
          )}

          {/* Bars over time; failed runs in red at the top of the scale */}
          <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 px-0.5 text-[10px] text-slate-400">
            <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <span className="flex items-center gap-1.5">
                <span className="inline-block h-2 w-2 rounded-sm" style={{ background: CHART_COLORS.speed }} /> 下载速度 (Mbps)
              </span>
              {showUpload && (
                <span className="flex items-center gap-1.5">
                  <span className="inline-block h-2 w-2 rounded-sm" style={{ background: CHART_COLORS.speedUp }} /> 上传速度 (Mbps)
                </span>
              )}
              {chartData.some((d) => !d.ok) && (
                <span className="flex items-center gap-1.5">
                  <span className="inline-block h-2 w-2 rounded-sm" style={{ background: CHART_COLORS.loss }} /> 下载失败
                </span>
              )}
              {showUpload && chartData.some((d) => d.upState === 'fail') && (
                <span className="flex items-center gap-1.5">
                  <span className="inline-block h-2 w-2 rounded-sm" style={{ background: CHART_COLORS.speedUpFail }} /> 上传失败
                </span>
              )}
              {single && <span className="text-amber-300/80">仅 1 个样本</span>}
            </span>
          </div>
          <div className="h-[170px]" data-testid="speed-chart">
            <ResponsiveContainer width="100%" height="100%">
              <BarChart data={chartData} margin={{ top: 8, right: 10, left: -10, bottom: 0 }}>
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
                  domain={[0, Math.ceil(yMax * 1.15)]}
                  tick={AXIS_TICK}
                  tickLine={false}
                  axisLine={false}
                  width={44}
                  unit=" M"
                  allowDecimals={false}
                />
                <Tooltip content={tooltip} cursor={{ fill: 'rgb(148 163 184 / 0.08)' }} />
                <Bar dataKey="mbps" name="下载速度" maxBarSize={22} radius={[4, 4, 0, 0]} isAnimationActive={false}>
                  {chartData.map((d) => (
                    <Cell key={d.ts} fill={CHART_COLORS.speed} fillOpacity={0.85} />
                  ))}
                </Bar>
                {showUpload && (
                  <Bar dataKey="up" name="上传速度" maxBarSize={22} radius={[4, 4, 0, 0]} isAnimationActive={false}>
                    {chartData.map((d) => (
                      <Cell key={d.ts} fill={CHART_COLORS.speedUp} fillOpacity={0.85} />
                    ))}
                  </Bar>
                )}
                <Bar dataKey="fail" name="失败" maxBarSize={22} radius={[4, 4, 0, 0]} isAnimationActive={false}>
                  {chartData.map((d) => (
                    <Cell key={d.ts} fill={CHART_COLORS.loss} fillOpacity={0.8} />
                  ))}
                </Bar>
                {showUpload && (
                  <Bar dataKey="upFail" name="上传失败" maxBarSize={22} radius={[4, 4, 0, 0]} isAnimationActive={false}>
                    {chartData.map((d) => (
                      <Cell key={d.ts} fill={CHART_COLORS.speedUpFail} fillOpacity={0.8} />
                    ))}
                  </Bar>
                )}
              </BarChart>
            </ResponsiveContainer>
          </div>
        </div>
      )}
    </section>
  )
}

function SpeedTile({
  icon,
  label,
  value,
  unit,
  sub,
  hero,
  bad,
  warn,
  tone,
  testId,
  hint,
}: {
  icon: React.ReactNode
  label: string
  value: string
  unit?: string
  sub?: string
  hero?: boolean
  bad?: boolean
  warn?: boolean
  tone?: 'down' | 'upload'
  testId?: string
  hint?: string
}) {
  const upload = tone === 'upload'
  return (
    <div
      className={[
        'min-w-0 rounded-xl border px-3 py-2.5',
        hero
          ? upload
            ? 'border-teal-300/25 bg-teal-400/[0.07]'
            : 'border-violet-300/25 bg-violet-400/[0.07]'
          : 'border-white/8 bg-white/[0.025]',
      ].join(' ')}
      data-testid={testId}
      title={hint}
    >
      <div
        className={[
          'flex items-center gap-1.5 text-[10px]',
          upload ? 'text-teal-300/70' : 'text-slate-500',
        ].join(' ')}
      >
        {icon}
        {label}
      </div>
      <div className="mt-1 flex items-baseline gap-1">
        <span
          className={[
            'font-mono font-semibold tabular-nums',
            hero ? 'text-[26px] leading-none' : 'text-[17px]',
            bad
              ? 'text-rose-300'
              : warn
                ? 'text-slate-500'
                : upload
                  ? 'text-teal-100'
                  : hero
                    ? 'text-violet-100'
                    : 'text-slate-100',
          ].join(' ')}
          data-testid={testId ? `${testId}-value` : hero ? 'speed-latest' : undefined}
        >
          {value}
        </span>
        {unit && <span className="text-[11px] text-slate-500">{unit}</span>}
      </div>
      {sub && <div className="mt-0.5 truncate text-[10px] text-slate-600" title={sub}>{sub}</div>}
    </div>
  )
}
