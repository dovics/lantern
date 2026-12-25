import { useMemo, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  CheckCircle2,
  CircleX,
  Globe,
  LoaderCircle,
  Play,
  RefreshCw,
} from 'lucide-react'
import {
  CartesianGrid,
  Line,
  LineChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'
import { runDnsTest } from '../api/client'
import type { DnsDomainSeries, DnsPoint, DnsTestResponse } from '../api/types'
import { useDnsMetricsQuery } from '../hooks/queries'
import { CHART_COLORS, makeTooltip, type TooltipRow } from '../lib/chartTheme'
import { fmtMs, fmtPct, hhmm, mmddhhmm, normalizeTs, RANGES, type TimeRange } from '../lib/phase2'
import { BackendNotReadyCard, isBackendNotReady, isBackendUnavailable, phase2ErrorText } from './Phase2Common'
import { useToast } from './Toast'

interface DnsDatum {
  ts: number
  t: string
  ms: number | null
  failMs: number | null
  ok: boolean
}

function toDnsData(points: DnsPoint[]): DnsDatum[] {
  const sorted = [...points]
    .map((p) => ({ ...p, tsSec: normalizeTs(p.ts) ?? 0 }))
    .filter((p) => p.tsSec > 0)
    .sort((a, b) => a.tsSec - b.tsSec)
  return sorted.map((p) => {
    const ms = typeof p.duration_ms === 'number' && Number.isFinite(p.duration_ms) ? p.duration_ms : null
    return {
      ts: p.tsSec,
      t: hhmm(p.tsSec),
      ms: p.ok ? ms : null,
      failMs: p.ok ? null : (ms ?? 0),
      ok: p.ok,
    }
  })
}

export function DnsSection({ demo }: { demo: boolean }) {
  const toast = useToast()
  const queryClient = useQueryClient()
  const [range, setRange] = useState<TimeRange>('24h')
  const [testResult, setTestResult] = useState<DnsTestResponse | null>(null)

  const query = useDnsMetricsQuery(range)
  const series = useMemo(() => query.data?.series ?? [], [query.data])
  const notReady =
    query.isError && (isBackendNotReady(query.error) || isBackendUnavailable(query.error))

  const testMutation = useMutation({
    mutationFn: () => runDnsTest(),
    onSuccess: (res) => {
      setTestResult(res)
      const okCount = res.results.filter((r) => r.ok).length
      toast.push(`DNS 测试完成：${okCount}/${res.results.length} 成功`, okCount === res.results.length ? 'success' : 'warn')
      void queryClient.invalidateQueries({ queryKey: ['dns-metrics'] })
    },
    onError: (err) => {
      if (isBackendNotReady(err) || isBackendUnavailable(err)) toast.push('DNS 测试后端尚未就绪', 'warn')
      else toast.push(err instanceof Error ? err.message : 'DNS 测试失败', 'warn')
    },
  })

  const resultByDomain = useMemo(() => {
    const m = new Map<string, DnsTestResponse['results'][number]>()
    for (const r of testResult?.results ?? []) m.set(r.domain, r)
    return m
  }, [testResult])

  const lastRun = query.data?.last_run_at

  return (
    <section className="glass rounded-2xl p-3.5" data-testid="dns-section">
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-blue-300/25 bg-blue-400/10 text-blue-200">
          <Globe size={15} />
        </span>
        <div className="min-w-0">
          <div className="text-[13px] font-semibold text-slate-100">DNS 解析监测</div>
          <div className="truncate text-[10.5px] text-slate-500">
            常用域名解析成功率与耗时
            {query.data?.resolver ? ` · 解析器 ${query.data.resolver}` : ''}
            {lastRun ? ` · 上次 ${mmddhhmm(lastRun)}` : ''}
          </div>
        </div>
        <div className="ml-auto flex flex-wrap items-center gap-2">
          <div className="flex items-center gap-0.5 rounded-lg border border-white/8 bg-white/[0.03] p-0.5" data-testid="dns-range">
            {RANGES.map((r) => (
              <button
                key={r}
                type="button"
                onClick={() => setRange(r)}
                data-testid={`dns-range-${r}`}
                aria-pressed={range === r}
                className={[
                  'rounded-md px-2 py-0.5 text-[11px] transition-colors',
                  range === r ? 'bg-blue-400/20 text-blue-100 ring-1 ring-blue-300/35' : 'text-slate-400 hover:text-slate-200',
                ].join(' ')}
              >
                {r}
              </button>
            ))}
          </div>
          <button
            type="button"
            onClick={() => testMutation.mutate()}
            disabled={testMutation.isPending || demo}
            data-testid="dns-test-now"
            className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-blue-400 to-indigo-500 px-3 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-50"
          >
            {testMutation.isPending ? <LoaderCircle size={13} className="animate-spin" /> : <Play size={13} />}
            {testMutation.isPending ? '测试中…' : '立即测试'}
          </button>
          <button
            type="button"
            onClick={() => void query.refetch()}
            disabled={query.isFetching}
            aria-label="刷新 DNS 数据"
            title="刷新 DNS 数据"
            className="rounded-lg border border-white/8 bg-white/[0.03] p-1.5 text-slate-400 hover:border-blue-300/35 hover:text-blue-200 disabled:opacity-50"
          >
            <RefreshCw size={12} className={query.isFetching ? 'animate-spin' : ''} />
          </button>
        </div>
      </div>

      {query.isLoading ? (
        <div className="grid grid-cols-1 gap-2.5 md:grid-cols-2 xl:grid-cols-3">
          {Array.from({ length: 3 }).map((_, i) => (
            <div key={i} className="h-[132px] animate-pulse rounded-xl bg-white/[0.04]" />
          ))}
        </div>
      ) : notReady ? (
        <BackendNotReadyCard
          title="DNS 监测后端尚未就绪"
          text={phase2ErrorText(query.error)}
          onRetry={() => void query.refetch()}
          testId="dns-not-ready"
        />
      ) : query.isError ? (
        <BackendNotReadyCard
          title="读取 DNS 监测数据失败"
          text={phase2ErrorText(query.error)}
          onRetry={() => void query.refetch()}
          testId="dns-error"
          tone="error"
        />
      ) : series.length === 0 ? (
        <div className="rounded-xl border border-white/8 bg-white/[0.025] px-3 py-6 text-center text-[12px] text-slate-500" data-testid="dns-empty">
          {testResult ? 'DNS 测试已执行，但尚无历史序列数据。' : '尚无 DNS 监测数据，点击「立即测试」执行一次解析测试。'}
          {testResult && <TestSummary result={testResult} />}
        </div>
      ) : (
        <>
          <div className="grid grid-cols-1 gap-2.5 md:grid-cols-2 xl:grid-cols-3" data-testid="dns-cards">
            {series.map((s) => (
              <DomainCard key={s.domain} series={s} result={resultByDomain.get(s.domain)} />
            ))}
          </div>
          {testResult && <TestSummary result={testResult} />}
        </>
      )}
    </section>
  )
}

function TestSummary({ result }: { result: DnsTestResponse }) {
  const failed = result.results.filter((r) => !r.ok)
  return (
    <div
      className={[
        'mt-3 rounded-xl border px-3 py-2 text-[11px]',
        failed.length === 0
          ? 'border-emerald-300/25 bg-emerald-400/[0.06] text-emerald-100'
          : 'border-amber-300/30 bg-amber-400/[0.08] text-amber-100',
      ].join(' ')}
      data-testid="dns-test-result"
    >
      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
        <CheckCircle2 size={12} className="shrink-0" />
        <span>
          即时测试 {result.ran_at ? `（${mmddhhmm(result.ran_at)}）` : ''}：{result.results.length - failed.length}/
          {result.results.length} 成功
        </span>
        {result.resolver && <span className="font-mono text-[10px] opacity-75">解析器 {result.resolver}</span>}
        {failed.length > 0 && (
          <span className="flex items-center gap-1 text-amber-200/90">
            <CircleX size={11} /> 失败：{failed.map((f) => f.domain).join('、')}
          </span>
        )}
      </div>
    </div>
  )
}

function DomainCard({
  series,
  result,
}: {
  series: DnsDomainSeries
  result?: DnsTestResponse['results'][number]
}) {
  const data = useMemo(() => toDnsData(series.points ?? []), [series.points])
  const s = series.summary
  const okPct = s?.ok_pct ?? (data.length > 0 ? (data.filter((d) => d.ok).length / data.length) * 100 : null)
  const healthy = okPct == null || okPct >= 99
  const hasPoints = data.length > 0
  const single = data.length === 1
  const lastOk = s?.last_ok ?? (hasPoints ? data[data.length - 1].ok : null)

  const tooltip = makeTooltip((raw) => {
    const d = raw as unknown as DnsDatum
    const rows: TooltipRow[] = d.ok
      ? [{ label: '解析耗时', value: fmtMs(d.ms), color: CHART_COLORS.dns }]
      : [{ label: '结果', value: '解析失败', color: CHART_COLORS.loss }]
    return { title: mmddhhmm(d.ts), rows }
  })

  const domMax = Math.max(1, ...data.map((d) => d.ms ?? d.failMs ?? 0))
  const yDomain: [number, number] = [0, Math.ceil(domMax * 1.25)]

  return (
    <article
      className="rounded-xl border border-white/8 bg-white/[0.025] p-3"
      data-testid="dns-card"
      data-domain={series.domain}
      data-ok={healthy ? 'true' : 'false'}
    >
      <div className="flex items-center gap-2">
        <span className="relative flex h-2.5 w-2.5 shrink-0">
          {healthy && lastOk !== false && (
            <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-emerald-400 opacity-40" />
          )}
          <span
            className="relative inline-flex h-2 w-2 rounded-full"
            style={{
              background: healthy && lastOk !== false ? '#34d399' : lastOk === false ? '#fb7185' : '#fbbf24',
            }}
          />
        </span>
        <span className="min-w-0 flex-1 truncate font-mono text-[12px] font-medium text-slate-100" title={series.domain}>
          {series.domain}
        </span>
        <span
          className="shrink-0 rounded-full px-1.5 py-px text-[9.5px]"
          style={{
            background: healthy ? 'rgba(52,211,153,0.14)' : 'rgba(251,113,133,0.16)',
            color: healthy ? '#6ee7b7' : '#fda4af',
          }}
        >
          {lastOk === false ? '最近失败' : healthy ? '正常' : '有失败'}
        </span>
      </div>

      <div className="mt-2 grid grid-cols-4 gap-1 text-[10px]">
        <MiniStat label="平均" value={s?.avg_ms != null ? fmtMs(s.avg_ms, 0) : '—'} />
        <MiniStat label="P95" value={s?.p95_ms != null ? fmtMs(s.p95_ms, 0) : '—'} />
        <MiniStat label="成功率" value={okPct != null ? fmtPct(okPct, 0) : '—'} tone={!healthy ? 'bad' : undefined} />
        <MiniStat label="失败" value={String(s?.failures ?? data.filter((d) => !d.ok).length)} tone={(s?.failures ?? 0) > 0 ? 'bad' : undefined} />
      </div>

      {/* Sparkline: duration over time; failed points are red markers on the baseline */}
      <div className="mt-2 h-[58px]">
        {hasPoints ? (
          <ResponsiveContainer width="100%" height="100%">
            <LineChart data={data} margin={{ top: 6, right: 4, left: 0, bottom: 0 }}>
              <XAxis dataKey="t" hide />
              <YAxis domain={yDomain} hide />
              <CartesianGrid stroke={CHART_COLORS.grid} vertical={false} />
              <Tooltip content={tooltip} cursor={{ stroke: 'rgb(148 163 184 / 0.3)', strokeDasharray: '3 3' }} />
              <Line
                type="monotone"
                dataKey="ms"
                stroke={CHART_COLORS.dns}
                strokeWidth={1.75}
                dot={single ? { r: 2.5, fill: CHART_COLORS.dns, stroke: 'none' } : false}
                connectNulls={false}
                isAnimationActive={false}
              />
              <Line
                type="monotone"
                dataKey="failMs"
                stroke="none"
                dot={(props: { cx?: number; cy?: number; payload?: DnsDatum; index?: number }) => {
                  const { cx, cy, payload, index } = props
                  if (cx == null || cy == null || !payload || payload.ok) return <g key={`f-${index}`} />
                  return (
                    <circle key={`f-${index}`} cx={cx} cy={cy} r={3} fill={CHART_COLORS.loss} stroke="rgb(7 11 20)" strokeWidth={1} />
                  )
                }}
                activeDot={false}
                isAnimationActive={false}
              />
            </LineChart>
          </ResponsiveContainer>
        ) : (
          <div className="flex h-full items-center justify-center rounded-lg border border-dashed border-white/8 text-[10.5px] text-slate-600">
            尚无样本
          </div>
        )}
      </div>

      {s?.last_error && (
        <div className="mt-1.5 truncate text-[10px] text-rose-300/85" title={s.last_error}>
          最近错误：{s.last_error}
        </div>
      )}

      {result && (
        <div className="mt-1.5 border-t border-white/6 pt-1.5 text-[10px] leading-relaxed" data-testid="dns-card-test">
          <div className="flex items-center gap-1.5">
            {result.ok ? (
              <CheckCircle2 size={11} className="shrink-0 text-emerald-300" />
            ) : (
              <CircleX size={11} className="shrink-0 text-rose-300" />
            )}
            <span className="text-slate-400">立即测试</span>
            {result.ok ? (
              <span className="font-mono text-slate-200">{fmtMs(result.duration_ms, 1)}</span>
            ) : (
              <span className="truncate text-rose-300" title={result.error}>
                {result.error || '解析失败'}
              </span>
            )}
          </div>
          {result.ok && (result.ips ?? []).length > 0 && (
            <div className="mt-0.5 truncate font-mono text-[10px] text-slate-500" title={(result.ips ?? []).join(', ')}>
              → {(result.ips ?? []).slice(0, 2).join(', ')}
              {(result.ips ?? []).length > 2 ? ` +${(result.ips ?? []).length - 2}` : ''}
            </div>
          )}
        </div>
      )}
    </article>
  )
}

function MiniStat({ label, value, tone }: { label: string; value: string; tone?: 'bad' }) {
  return (
    <div className="min-w-0">
      <div className="text-[9px] text-slate-600">{label}</div>
      <div className={['truncate font-mono text-[10.5px]', tone === 'bad' ? 'text-rose-300' : 'text-slate-200'].join(' ')}>
        {value}
      </div>
    </div>
  )
}
