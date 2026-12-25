import { useCallback, useMemo, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { AnimatePresence, motion } from 'framer-motion'
import {
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Info,
  LoaderCircle,
  RefreshCw,
  Router,
  Search,
  ShieldAlert,
  ShieldCheck,
  X,
} from 'lucide-react'
import { ApiError, acceptGatewayBaseline, ackAllSecurityEvents, ackSecurityEvent } from '../api/client'
import type { SecurityEvent, SecurityStatusResponse } from '../api/types'
import {
  queryKeys,
  useSecurityEventsQuery,
  useSecurityStatusQuery,
} from '../hooks/queries'
import { formatDateTime, relativeTime } from '../lib/deviceMeta'
import { p3ErrMsg, p3ErrorText, isP3NotReady, isP3Unavailable } from '../lib/p3Error'
import {
  SECURITY_RANGES,
  securityKindMeta,
  securityRiskMeta,
  SEVERITY_META,
  SEVERITY_ORDER,
  severityMeta,
  type SecurityRange,
} from '../lib/p3Meta'
import { useNav } from './NavContext'
import { useToast } from './Toast'
import { ExposureSection } from './ExposureSection'

type SecurityTab = 'arp' | 'exposure'

const SEVERITY_FILTERS = ['all', ...SEVERITY_ORDER] as const
type SeverityFilter = (typeof SEVERITY_FILTERS)[number]

export function SecurityView() {
  const [tab, setTab] = useState<SecurityTab>('arp')
  const statusQuery = useSecurityStatusQuery()
  const status = statusQuery.data
  const notReady =
    statusQuery.isError && (isP3NotReady(statusQuery.error) || isP3Unavailable(statusQuery.error))

  return (
    <div className="flex h-full min-h-0 flex-col gap-3" data-testid="security-view">
      {/* Header */}
      <div className="glass flex shrink-0 flex-wrap items-center gap-3 rounded-2xl px-4 py-3">
        <div className="flex min-w-0 items-center gap-2.5">
          <span className="flex h-9 w-9 items-center justify-center rounded-xl border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
            <ShieldCheck size={17} />
          </span>
          <div className="min-w-0">
            <div className="text-[14px] font-semibold text-slate-100">安全中心</div>
            <div className="truncate text-[11px] text-slate-500">
              ARP 安全监测（IP 冲突 / 网关 MAC / rogue 路由器）与公网暴露自检
            </div>
          </div>
        </div>
        <div className="ml-auto flex items-center gap-2">
          <div
            role="tablist"
            aria-label="安全中心子视图"
            className="flex items-center gap-1 rounded-full border border-white/8 bg-white/[0.03] p-1"
            data-testid="security-tabs"
          >
            <SubTab
              active={tab === 'arp'}
              onClick={() => setTab('arp')}
              icon={<ShieldAlert size={12} />}
              label="ARP 安全"
              testId="security-tab-arp"
            />
            <SubTab
              active={tab === 'exposure'}
              onClick={() => setTab('exposure')}
              icon={<Router size={12} className="rotate-180" />}
              label="公网暴露自检"
              testId="security-tab-exposure"
            />
          </div>
          {tab === 'arp' && (
            <button
              type="button"
              onClick={() => {
                void statusQuery.refetch()
              }}
              disabled={statusQuery.isFetching}
              aria-label="刷新安全状态"
              title="刷新安全状态"
              className="rounded-lg border border-white/8 bg-white/[0.03] p-1.5 text-slate-400 hover:border-cyan-300/35 hover:text-cyan-200 disabled:opacity-50"
            >
              <RefreshCw size={12} className={statusQuery.isFetching ? 'animate-spin' : ''} />
            </button>
          )}
        </div>
      </div>

      {tab === 'arp' ? (
        notReady ? (
          <NotReadyBlock
            title="Phase 3 后端尚未就绪"
            text={p3ErrorText(statusQuery.error)}
            onRetry={() => void statusQuery.refetch()}
            testId="security-not-ready"
          />
        ) : statusQuery.isError ? (
          <NotReadyBlock
            title="读取安全状态失败"
            text={p3ErrorText(statusQuery.error)}
            onRetry={() => void statusQuery.refetch()}
            testId="security-error"
            tone="error"
          />
        ) : (
          <ArpSafetySection status={status} loading={statusQuery.isLoading} />
        )
      ) : (
        <ExposureSection />
      )}
    </div>
  )
}

function SubTab({
  active,
  onClick,
  icon,
  label,
  testId,
}: {
  active: boolean
  onClick: () => void
  icon: React.ReactNode
  label: string
  testId: string
}) {
  return (
    <button
      type="button"
      role="tab"
      aria-selected={active}
      onClick={onClick}
      data-testid={testId}
      className={[
        'flex items-center gap-1.5 rounded-full px-3 py-1 text-[12px] transition-all',
        active
          ? 'bg-gradient-to-r from-cyan-400/22 to-blue-500/10 text-cyan-50 ring-1 ring-cyan-300/40'
          : 'text-slate-400 hover:bg-white/[0.06] hover:text-slate-200',
      ].join(' ')}
    >
      {icon}
      <span className="whitespace-nowrap font-medium">{label}</span>
    </button>
  )
}

function NotReadyBlock({
  title,
  text,
  onRetry,
  testId,
  tone = 'muted',
}: {
  title: string
  text: string
  onRetry?: () => void
  testId?: string
  tone?: 'muted' | 'error'
}) {
  const Icon = tone === 'error' ? AlertTriangle : Info
  return (
    <div className="flex flex-1 items-center justify-center p-6" data-testid={testId}>
      <div className="glass flex max-w-[460px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
        <div
          className={[
            'flex h-12 w-12 items-center justify-center rounded-full border',
            tone === 'error'
              ? 'border-rose-300/30 bg-rose-400/10 text-rose-200'
              : 'border-cyan-300/25 bg-cyan-400/10 text-cyan-200',
          ].join(' ')}
        >
          <Icon size={22} />
        </div>
        <div className="text-[14px] font-semibold text-slate-100">{title}</div>
        <div className="text-[12px] leading-relaxed text-slate-400">{text}</div>
        {onRetry && (
          <button
            type="button"
            onClick={onRetry}
            className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-1.5 text-[12px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
          >
            <RefreshCw size={13} /> 重试
          </button>
        )}
      </div>
    </div>
  )
}

// ---------------------------------------------------------------------------
// A. ARP safety
// ---------------------------------------------------------------------------

function ArpSafetySection({
  status,
  loading,
}: {
  status: SecurityStatusResponse | undefined
  loading: boolean
}) {
  const toast = useToast()
  const queryClient = useQueryClient()
  const nav = useNav()
  const [range, setRange] = useState<SecurityRange>('24h')
  const [kind, setKind] = useState<string>('all')
  const [severity, setSeverity] = useState<SeverityFilter>('all')
  const [search, setSearch] = useState('')
  const [ackSupported, setAckSupported] = useState(true)

  const eventsQuery = useSecurityEventsQuery(range)
  const events = useMemo(() => eventsQuery.data?.events ?? [], [eventsQuery.data])

  const eventsNotReady =
    eventsQuery.isError && (isP3NotReady(eventsQuery.error) || isP3Unavailable(eventsQuery.error))

  const invalidate = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: queryKeys.securityStatus })
    void queryClient.invalidateQueries({ queryKey: ['security-events'] })
    void queryClient.invalidateQueries({ queryKey: queryKeys.exposure })
  }, [queryClient])

  const acceptMutation = useMutation({
    mutationFn: () => acceptGatewayBaseline(),
    onSuccess: () => {
      toast.push('已将当前网关 MAC 设为新基线', 'success')
      invalidate()
    },
    onError: (err) => toast.push(p3ErrMsg(err, '接受新网关基线失败'), 'warn'),
  })

  const ackMutation = useMutation({
    mutationFn: (id: number) => ackSecurityEvent(id),
    onSuccess: () => invalidate(),
    onError: (err) => {
      if (err instanceof ApiError && (err.status === 404 || err.status === 501)) {
        setAckSupported(false)
        toast.push('后端不支持事件确认（已隐藏确认按钮）', 'info')
      } else {
        toast.push(p3ErrMsg(err, '确认事件失败'), 'warn')
      }
    },
  })

  const ackAllMutation = useMutation({
    mutationFn: () => ackAllSecurityEvents(),
    onSuccess: () => {
      toast.push('已确认全部未处理事件', 'success')
      invalidate()
    },
    onError: (err) => {
      if (err instanceof ApiError && (err.status === 404 || err.status === 501)) {
        setAckSupported(false)
        toast.push('后端不支持批量确认（已隐藏确认按钮）', 'info')
      } else {
        toast.push(p3ErrMsg(err, '批量确认失败'), 'warn')
      }
    },
  })

  const risk = securityRiskMeta(status?.risk)
  const RiskIcon = risk.icon
  const gw = status?.gateway ?? null
  const gwMismatch = gw ? gw.mac_matches === false : false
  const unackedHigh = status?.unacked_high ?? 0

  const kindCounts = useMemo(() => {
    const counts: Record<string, number> = { ...(status?.counts_by_kind ?? {}) }
    for (const e of events) {
      if (e.kind && counts[e.kind] == null) counts[e.kind] = 0
    }
    return counts
  }, [status, events])

  // Filter client-side (backend also accepts kind/severity, but client-side
  // keeps pills instant and consistent with ranges).
  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase()
    return events.filter((e) => {
      if (kind !== 'all' && (e.kind ?? '') !== kind) return false
      if (severity !== 'all' && (e.severity ?? 'info') !== severity) return false
      if (q) {
        const hay = [e.ip, e.mac, e.detail, e.kind, ...metaValues(e.meta)].filter(Boolean).join(' ').toLowerCase()
        if (!hay.includes(q)) return false
      }
      return true
    })
  }, [events, kind, severity, search])

  const sorted = useMemo(() => [...filtered].sort((a, b) => (b.ts ?? 0) - (a.ts ?? 0)), [filtered])

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto pr-0.5 [&>*]:shrink-0" data-testid="security-arp">
      {/* Risk banner */}
      <div
        className={`flex flex-wrap items-center gap-3 rounded-2xl border px-4 py-3 ${risk.bg} ${risk.border} ${risk.color === '#fb7185' ? 'shadow-[0_0_34px_-12px_rgba(251,113,133,0.65)]' : ''}`}
        data-testid="security-risk-banner"
        data-risk={status?.risk ?? 'none'}
      >
        <span
          className="relative flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border"
          style={{ borderColor: `${risk.color}55`, background: `${risk.color}18`, color: risk.color }}
        >
          {(status?.risk === 'high' || status?.risk === 'medium') && (
            <span
              className="absolute inset-0 animate-ping rounded-xl opacity-30"
              style={{ background: risk.color }}
            />
          )}
          <RiskIcon size={19} className="relative" />
        </span>
        <div className="min-w-0">
          <div className="flex items-center gap-2">
            <span className="text-[14px] font-semibold" style={{ color: risk.color }}>
              {risk.label}
            </span>
            <span className="rounded bg-white/[0.06] px-1.5 py-px font-mono text-[10px] text-slate-400">
              {status?.risk ?? 'none'}
            </span>
            {status?.ok === false && (
              <span className="rounded bg-amber-400/15 px-1.5 py-px text-[10px] text-amber-200">检测未就绪</span>
            )}
          </div>
          <div className="mt-0.5 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-slate-400">
            <span>
              24h 事件 <span className="font-mono text-slate-200">{status?.events_24h ?? 0}</span>
            </span>
            <span>
              未确认高危{' '}
              <span className={`font-mono ${unackedHigh > 0 ? 'font-semibold text-rose-300' : 'text-slate-200'}`}>
                {unackedHigh}
              </span>
            </span>
            <span className="flex items-center gap-1">
              <Clock size={11} />
              {status?.last_check_at ? `最后检查 ${relativeTime(status.last_check_at)}` : '尚未检查'}
            </span>
            {status?.exposure && (
              <span
                className="rounded bg-white/[0.06] px-1.5 py-px text-[10px] text-slate-300"
                title="公网暴露自检风险摘要（详见「公网暴露自检」标签）"
                data-testid="security-banner-exposure"
              >
                公网暴露 {securityRiskMeta(status.exposure.risk).label}
                {status.exposure.score != null ? ` · 评分 ${status.exposure.score}` : ''}
              </span>
            )}
          </div>
        </div>
        <div className="ml-auto flex items-center gap-2">
          {unackedHigh > 0 && ackSupported && (
            <button
              type="button"
              onClick={() => ackAllMutation.mutate()}
              disabled={ackAllMutation.isPending}
              data-testid="security-ack-all"
              className="flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.05] px-3 py-1.5 text-[11.5px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100 disabled:opacity-50"
            >
              {ackAllMutation.isPending ? <LoaderCircle size={12} className="animate-spin" /> : <CheckCircle2 size={12} />}
              确认全部高危
            </button>
          )}
        </div>
      </div>

      {/* Gateway card */}
      {loading && !status ? (
        <div className="glass h-[108px] animate-pulse rounded-2xl opacity-60" />
      ) : (
        <div
          className={`glass flex flex-wrap items-center gap-3 rounded-2xl px-4 py-3 ${gwMismatch ? 'border-rose-300/45' : ''}`}
          data-testid="security-gateway-card"
          data-mismatch={gwMismatch ? 'true' : 'false'}
        >
          <span
            className={[
              'flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border',
              gwMismatch
                ? 'border-rose-300/45 bg-rose-500/15 text-rose-200'
                : 'border-cyan-300/25 bg-cyan-400/10 text-cyan-200',
            ].join(' ')}
          >
            <Router size={18} />
          </span>
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-[13px] font-semibold text-slate-100">网关</span>
              <span className="font-mono text-[11.5px] text-slate-300">{gw?.ip || '—'}</span>
              {gw ? (
                gw.mac_matches !== false ? (
                  <span
                    className="flex items-center gap-1 rounded-full border border-emerald-300/30 bg-emerald-400/12 px-2 py-0.5 text-[10px] text-emerald-200"
                    data-testid="security-gateway-match"
                  >
                    <CheckCircle2 size={10} /> MAC 与基线一致
                  </span>
                ) : (
                  <span
                    className="flex items-center gap-1 rounded-full border border-rose-300/45 bg-rose-500/15 px-2 py-0.5 text-[10px] font-semibold text-rose-200"
                    data-testid="security-gateway-mismatch"
                  >
                    <ShieldAlert size={10} /> 网关 MAC 已变化
                  </span>
                )
              ) : (
                <span className="rounded-full bg-white/[0.05] px-2 py-0.5 text-[10px] text-slate-400">尚未记录网关</span>
              )}
            </div>
            <div className="mt-1 grid grid-cols-1 gap-x-4 gap-y-0.5 text-[10.5px] text-slate-500 sm:grid-cols-2">
              <span>
                当前 MAC <span className="font-mono text-slate-300">{gw?.mac || '—'}</span>
              </span>
              <span>
                基线 MAC{' '}
                <span className={`font-mono ${gwMismatch ? 'text-rose-200' : 'text-slate-300'}`}>
                  {gw?.baseline_mac || '—'}
                </span>
                {gw?.baseline_at ? ` · ${formatDateTime(gw.baseline_at)}` : ''}
              </span>
            </div>
          </div>
          {gwMismatch && (
            <button
              type="button"
              onClick={() => acceptMutation.mutate()}
              disabled={acceptMutation.isPending}
              data-testid="security-accept-baseline"
              className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-amber-400 to-orange-500 px-3 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-50"
              title="如果确认网关设备更换/固件升级导致 MAC 变化，可接受当前 MAC 为新基线"
            >
              {acceptMutation.isPending ? <LoaderCircle size={13} className="animate-spin" /> : <CheckCircle2 size={13} />}
              接受当前网关为新基线
            </button>
          )}
        </div>
      )}

      {/* Events */}
      <div className="glass flex flex-col rounded-2xl p-3.5" data-testid="security-events-card">
        <div className="mb-2.5 flex flex-wrap items-center gap-2">
          <span className="text-[12.5px] font-semibold text-slate-200">安全事件</span>
          <span className="font-mono text-[10.5px] text-slate-500">{eventsQuery.data?.count ?? events.length} 条</span>
          <div className="ml-auto flex flex-wrap items-center gap-2">
            <div className="flex items-center gap-0.5 rounded-lg border border-white/8 bg-white/[0.03] p-0.5" data-testid="security-range">
              {SECURITY_RANGES.map((r) => (
                <button
                  key={r}
                  type="button"
                  onClick={() => setRange(r)}
                  data-testid={`security-range-${r}`}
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
            <select
              value={severity}
              onChange={(e) => setSeverity(e.target.value as SeverityFilter)}
              data-testid="security-severity-filter"
              aria-label="按严重级别过滤"
              className="rounded-lg border border-white/10 bg-ink-800 px-2 py-1 text-[11px] text-slate-200 outline-none focus:border-cyan-300/50"
            >
              <option value="all">全部级别</option>
              {SEVERITY_ORDER.map((s) => (
                <option key={s} value={s}>
                  {SEVERITY_META[s].label}
                </option>
              ))}
            </select>
            <div className="relative w-[180px]">
              <Search size={12} className="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 text-slate-500" />
              <input
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                placeholder="搜索 IP / MAC / 描述…"
                data-testid="security-search"
                className="w-full rounded-lg border border-white/10 bg-white/[0.04] py-1 pr-6 pl-7 text-[11.5px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-cyan-300/50"
              />
              {search && (
                <button
                  type="button"
                  onClick={() => setSearch('')}
                  className="absolute top-1/2 right-2 -translate-y-1/2 text-slate-500 hover:text-slate-200"
                  aria-label="清除搜索"
                >
                  <X size={11} />
                </button>
              )}
            </div>
            <button
              type="button"
              onClick={() => void eventsQuery.refetch()}
              disabled={eventsQuery.isFetching}
              aria-label="刷新事件"
              title="刷新事件"
              className="rounded-lg border border-white/8 bg-white/[0.03] p-1.5 text-slate-400 hover:border-cyan-300/35 hover:text-cyan-200 disabled:opacity-50"
            >
              <RefreshCw size={12} className={eventsQuery.isFetching ? 'animate-spin' : ''} />
            </button>
          </div>
        </div>

        {/* kind pills */}
        <div className="mb-2.5 flex flex-wrap items-center gap-1.5" data-testid="security-kind-filter">
          <KindPill active={kind === 'all'} onClick={() => setKind('all')} label="全部" count={events.length} />
          {Object.keys(kindCounts).map((k) => {
            const meta = securityKindMeta(k)
            const Icon = meta.icon
            const count = kindCounts[k] ?? 0
            const visible = events.some((e) => (e.kind ?? '') === k)
            if (count === 0 && !visible && kind !== k) return null
            return (
              <KindPill
                key={k}
                active={kind === k}
                onClick={() => setKind(k)}
                label={meta.label}
                count={count}
                icon={<Icon size={11} style={{ color: meta.color }} />}
                testId={`security-kind-${k}`}
              />
            )
          })}
        </div>

        {eventsQuery.isLoading ? (
          <div className="space-y-2">
            {Array.from({ length: 3 }).map((_, i) => (
              <div key={i} className="h-[72px] animate-pulse rounded-xl bg-white/[0.04]" />
            ))}
          </div>
        ) : eventsNotReady ? (
          <div
            className="rounded-xl border border-white/8 bg-white/[0.025] px-3 py-5 text-center text-[11.5px] text-slate-500"
            data-testid="security-events-not-ready"
          >
            Phase 3 后端尚未就绪：{p3ErrorText(eventsQuery.error)}
          </div>
        ) : eventsQuery.isError ? (
          <div className="rounded-xl border border-rose-400/30 bg-rose-500/10 px-3 py-3 text-center text-[11.5px] text-rose-200">
            读取安全事件失败：{p3ErrorText(eventsQuery.error)}
          </div>
        ) : events.length === 0 ? (
          <div
            className="flex flex-col items-center gap-2 rounded-xl border border-white/8 bg-white/[0.025] px-3 py-8 text-center"
            data-testid="security-events-empty"
          >
            <div className="flex h-11 w-11 items-center justify-center rounded-full border border-emerald-300/25 bg-emerald-400/10 text-emerald-200">
              <ShieldCheck size={20} />
            </div>
            <div className="text-[13px] font-semibold text-slate-200">未发现安全事件</div>
            <div className="max-w-[440px] text-[11.5px] leading-relaxed text-slate-500">
              当前时间范围内没有 ARP 异常。LANtern 以被动方式监测局域网中的 IP 冲突、网关 MAC 突变、疑似 rogue 路由器 / DHCP 与 ARP 欺骗迹象，发现异常时会在此列出并触发通知。
            </div>
          </div>
        ) : sorted.length === 0 ? (
          <div className="rounded-xl border border-white/8 bg-white/[0.025] px-3 py-5 text-center text-[11.5px] text-slate-500" data-testid="security-events-no-match">
            没有符合过滤条件的事件。
            <button
              type="button"
              onClick={() => {
                setKind('all')
                setSeverity('all')
                setSearch('')
              }}
              className="ml-2 text-cyan-300 hover:underline"
            >
              清除过滤
            </button>
          </div>
        ) : (
          <div className="flex flex-col gap-1.5" data-testid="security-events-list">
            <AnimatePresence initial={false}>
              {sorted.map((e) => (
                <EventRow
                  key={e.id}
                  e={e}
                  ackSupported={ackSupported}
                  acking={ackMutation.isPending && ackMutation.variables === e.id}
                  onAck={() => ackMutation.mutate(e.id)}
                  onOpenDevice={
                    e.ip
                      ? () => {
                          // Jump to topology; device lookup happens there by id only,
                          // so just open the topology view.
                          nav.openDevice({ view: 'topology' })
                        }
                      : undefined
                  }
                />
              ))}
            </AnimatePresence>
          </div>
        )}
      </div>
    </div>
  )
}

function metaValues(meta: Record<string, unknown> | null | undefined): string[] {
  if (!meta || typeof meta !== 'object') return []
  const out: string[] = []
  for (const v of Object.values(meta)) {
    if (v == null) continue
    if (typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean') out.push(String(v))
    else if (Array.isArray(v)) out.push(...v.map((x) => (typeof x === 'object' ? JSON.stringify(x) : String(x))))
    else if (typeof v === 'object') out.push(JSON.stringify(v))
  }
  return out
}

function KindPill({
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

function metaEntries(meta: Record<string, unknown> | null | undefined): { key: string; value: string }[] {
  if (!meta || typeof meta !== 'object') return []
  return Object.entries(meta)
    .filter(([, v]) => v !== undefined)
    .map(([key, v]) => ({
      key,
      value: typeof v === 'string' ? v : typeof v === 'number' || typeof v === 'boolean' ? String(v) : JSON.stringify(v),
    }))
}

function EventRow({
  e,
  ackSupported,
  acking,
  onAck,
}: {
  e: SecurityEvent
  ackSupported: boolean
  acking: boolean
  onAck: () => void
  onOpenDevice?: () => void
}) {
  const [open, setOpen] = useState(false)
  const sev = severityMeta(e.severity)
  const kind = securityKindMeta(e.kind)
  const Icon = kind.icon
  const entries = metaEntries(e.meta)
  const hasMeta = entries.length > 0
  return (
    <motion.article
      layout
      initial={{ opacity: 0, y: 6 }}
      animate={{ opacity: 1, y: 0 }}
      exit={{ opacity: 0 }}
      transition={{ duration: 0.15 }}
      data-testid="security-event-row"
      data-event-id={e.id}
      data-kind={e.kind ?? ''}
      data-severity={e.severity ?? 'info'}
      className={[
        'relative overflow-hidden rounded-xl border bg-white/[0.02] pl-3 transition-colors',
        e.acked_at ? 'border-white/5 opacity-70' : 'border-white/8',
      ].join(' ')}
    >
      {/* severity colour bar */}
      <span className={`absolute inset-y-0 left-0 w-[3px] ${sev.bar}`} />
      <div className="flex items-start gap-2.5 py-2 pr-2.5 pl-2">
        <span
          className="mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border"
          style={{ borderColor: `${kind.color}40`, background: `${kind.color}14`, color: kind.color }}
        >
          <Icon size={14} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-[12px] font-medium text-slate-100">{kind.label}</span>
            <span className={`rounded px-1.5 py-px text-[9.5px] ${sev.bg}`} style={{ color: sev.color }}>
              {sev.label}
            </span>
            {e.ip && <span className="font-mono text-[10.5px] text-slate-300">{e.ip}</span>}
            {e.mac && <span className="font-mono text-[10px] text-slate-500">{e.mac}</span>}
            {e.acked_at && (
              <span className="rounded bg-white/[0.05] px-1.5 py-px text-[9.5px] text-slate-400">已确认</span>
            )}
            <span
              className="ml-auto shrink-0 text-[10px] text-slate-500"
              title={formatDateTime(e.ts)}
            >
              {relativeTime(e.ts)}
            </span>
          </div>
          {e.detail && <p className="mt-1 text-[11.5px] leading-relaxed text-slate-400">{e.detail}</p>}
          <div className="mt-1 flex flex-wrap items-center gap-2">
            {hasMeta && (
              <button
                type="button"
                onClick={() => setOpen((v) => !v)}
                aria-expanded={open}
                data-testid="security-event-meta-toggle"
                className="flex items-center gap-1 text-[10.5px] text-slate-500 hover:text-cyan-200"
              >
                {open ? <ChevronDown size={11} /> : <ChevronRight size={11} />}
                详情（{entries.length}）
              </button>
            )}
            {!e.acked_at && ackSupported && (
              <button
                type="button"
                onClick={onAck}
                disabled={acking}
                data-testid="security-event-ack"
                className="flex items-center gap-1 text-[10.5px] text-slate-500 hover:text-emerald-200 disabled:opacity-50"
              >
                {acking ? <LoaderCircle size={10} className="animate-spin" /> : <CheckCircle2 size={10} />}
                确认
              </button>
            )}
          </div>
        </div>
      </div>
      <AnimatePresence initial={false}>
        {open && hasMeta && (
          <motion.div
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: 'auto', opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            className="overflow-hidden"
          >
            <div className="ml-2 border-t border-white/6 px-2 py-2 pl-9" data-testid="security-event-meta">
              <table className="w-full text-left text-[10.5px]">
                <tbody>
                  {entries.map(({ key, value }) => (
                    <tr key={key} className="align-top">
                      <td className="w-[110px] pr-2 py-0.5 font-mono text-slate-500">{key}</td>
                      <td className="py-0.5 font-mono break-all text-slate-300">{value}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </motion.div>
        )}
      </AnimatePresence>
    </motion.article>
  )
}
