import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  Globe,
  Info,
  Lightbulb,
  LoaderCircle,
  Lock,
  Play,
  Radar,
  RefreshCw,
  Router,
  ShieldCheck,
} from 'lucide-react'
import { runExposureCheck } from '../api/client'
import type { ExposureLocalListener, ExposureMapping, ExposureReport } from '../api/types'
import { queryKeys, useExposureQuery } from '../hooks/queries'
import { formatDateTime, relativeTime } from '../lib/deviceMeta'
import { p3ErrMsg, p3ErrorText, isP3NotReady, isP3Unavailable } from '../lib/p3Error'
import { RISK_LABELS, securityRiskMeta } from '../lib/p3Meta'
import { useToast } from './Toast'

export function ExposureSection() {
  const toast = useToast()
  const queryClient = useQueryClient()
  const query = useExposureQuery()
  const [checking, setChecking] = useState(false)
  const report = query.data
  const notReady =
    query.isError && (isP3NotReady(query.error) || isP3Unavailable(query.error))

  const checkMutation = useMutation({
    mutationFn: () => runExposureCheck(),
    onSuccess: (res) => {
      queryClient.setQueryData(queryKeys.exposure, res)
      toast.push('公网暴露自检完成', 'success')
    },
    onError: (err) => toast.push(p3ErrMsg(err, '暴露自检失败'), 'warn'),
  })

  const runCheck = () => {
    if (checking || checkMutation.isPending) return
    setChecking(true)
    checkMutation.mutate(undefined, {
      onSettled: () => window.setTimeout(() => setChecking(false), 300),
    })
  }

  if (query.isLoading) {
    return (
      <div className="flex min-h-0 flex-1 flex-col gap-3" data-testid="exposure-loading">
        <div className="glass h-[150px] animate-pulse rounded-2xl opacity-60" />
        <div className="glass h-[200px] animate-pulse rounded-2xl opacity-60" />
      </div>
    )
  }

  if (notReady) {
    return (
      <div className="flex flex-1 items-center justify-center p-6" data-testid="exposure-not-ready">
        <div className="glass flex max-w-[460px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
          <div className="flex h-12 w-12 items-center justify-center rounded-full border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
            <Info size={22} />
          </div>
          <div className="text-[14px] font-semibold text-slate-100">Phase 3 后端尚未就绪</div>
          <div className="text-[12px] leading-relaxed text-slate-400">{p3ErrorText(query.error)}</div>
          <button
            type="button"
            onClick={() => void query.refetch()}
            className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-1.5 text-[12px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
          >
            <RefreshCw size={13} /> 重试
          </button>
        </div>
      </div>
    )
  }

  if (query.isError) {
    return (
      <div className="flex flex-1 items-center justify-center p-6" data-testid="exposure-error">
        <div className="glass flex max-w-[460px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
          <div className="flex h-12 w-12 items-center justify-center rounded-full border border-rose-300/30 bg-rose-400/10 text-rose-200">
            <AlertTriangle size={22} />
          </div>
          <div className="text-[14px] font-semibold text-slate-100">读取暴露自检结果失败</div>
          <div className="text-[12px] leading-relaxed text-slate-400">{p3ErrorText(query.error)}</div>
          <button
            type="button"
            onClick={() => void query.refetch()}
            className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-1.5 text-[12px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
          >
            <RefreshCw size={13} /> 重试
          </button>
        </div>
      </div>
    )
  }

  if (!report) return null

  if (report.available === false) {
    return (
      <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto pr-0.5 [&>*]:shrink-0">
        <div className="flex flex-1 items-center justify-center p-4" data-testid="exposure-unavailable">
          <div className="glass flex max-w-[480px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
            <div className="flex h-12 w-12 items-center justify-center rounded-full border border-slate-300/25 bg-slate-400/10 text-slate-300">
              <Globe size={22} />
            </div>
            <div className="text-[14px] font-semibold text-slate-100">公网暴露自检当前不可用</div>
            <div className="text-[12px] leading-relaxed text-slate-400">
              {report.reason || '后端暂未执行暴露自检（可能 UPnP 未连接或本机监听不可读）。'}
            </div>
            <button
              type="button"
              onClick={runCheck}
              disabled={checking || checkMutation.isPending}
              data-testid="exposure-recheck"
              className="mt-1 flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-50"
            >
              {checking || checkMutation.isPending ? (
                <LoaderCircle size={13} className="animate-spin" />
              ) : (
                <Play size={13} />
              )}
              {checking || checkMutation.isPending ? '检查中…' : '重新检查'}
            </button>
          </div>
        </div>
      </div>
    )
  }

  return <ExposureBody report={report} checking={checking || checkMutation.isPending} onRecheck={runCheck} />
}

function ExposureBody({
  report,
  checking,
  onRecheck,
}: {
  report: ExposureReport
  checking: boolean
  onRecheck: () => void
}) {
  const mappings = report.mappings ?? []
  const listeners = report.local_listeners ?? []
  const summary = report.summary ?? {}
  const vm = report.vm ?? {}
  const notes = report.notes ?? []
  const recs = (summary.recommendations ?? []).filter(Boolean)
  const riskKey = summary.risk ?? 'none'
  const risk = securityRiskMeta(riskKey)
  const RiskIcon = risk.icon
  const score = typeof summary.score === 'number' ? Math.max(0, Math.min(100, summary.score)) : null
  const exposed = summary.exposed_mappings ?? vm.exposed_entries ?? mappings.length
  const high = summary.high_risk ?? vm.high_risk ?? 0
  const medium = summary.medium_risk ?? vm.medium_risk ?? 0
  const toolOwned = vm.tool_owned ?? mappings.filter((m) => m.tool_owned).length
  const sensitivePorts = Array.isArray(summary.sensitive_local_ports)
    ? summary.sensitive_local_ports
    : listeners.filter((l) => l.sensitive).map((l) => l.port)

  return (
    <>
      {/* Re-check bar */}
      <div className="flex flex-wrap items-center gap-2 px-0.5">
        <span className="text-[11px] text-slate-500">
          自检基于 x99 本地视角（UPnP 映射表 + 本机监听端口），公网是否可达无法从内部验证。
        </span>
        <button
          type="button"
          onClick={onRecheck}
          disabled={checking}
          data-testid="exposure-recheck"
          className="ml-auto flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-3 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-50"
        >
          {checking ? <LoaderCircle size={13} className="animate-spin" /> : <Play size={13} />}
          {checking ? '检查中…' : '重新检查'}
        </button>
      </div>

      {report.upnp_available === false && report.reason && (
        <div
          className="flex items-start gap-2 rounded-2xl border border-amber-300/30 bg-amber-400/[0.07] px-3.5 py-2.5 text-[11.5px] leading-relaxed text-amber-100"
          data-testid="exposure-upnp-note"
        >
          <AlertTriangle size={14} className="mt-0.5 shrink-0 text-amber-300" />
          <span>UPnP 不可用：{report.reason}（仍展示本机监听端口与台账中的自有映射）</span>
        </div>
      )}

      {/* Risk score card */}
      <div
        className={`glass flex flex-wrap items-center gap-4 rounded-2xl border px-4 py-3.5 ${risk.border}`}
        data-testid="exposure-risk-card"
        data-risk={riskKey}
      >
        <ScoreRing score={score} color={risk.color} />
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <span
              className="flex h-7 w-7 items-center justify-center rounded-lg border"
              style={{ borderColor: `${risk.color}55`, background: `${risk.color}18`, color: risk.color }}
            >
              <RiskIcon size={15} />
            </span>
            <span className="text-[15px] font-semibold" style={{ color: risk.color }}>
              暴露风险：{RISK_LABELS[riskKey] ?? riskKey}
            </span>
            <span className="rounded bg-white/[0.06] px-1.5 py-px font-mono text-[10px] text-slate-400">{riskKey}</span>
            {report.upnp_available === false && (
              <span className="rounded bg-amber-400/15 px-1.5 py-px text-[10px] text-amber-200">UPnP 不可用</span>
            )}
          </div>
          <div className="mt-2 grid grid-cols-2 gap-1.5 sm:grid-cols-3 lg:grid-cols-5" data-testid="exposure-summary">
            <ScoreChip label="暴露映射" value={String(exposed)} tone={exposed > 0 ? 'warn' : undefined} />
            <ScoreChip label="高风险" value={String(high)} tone={high > 0 ? 'bad' : undefined} />
            <ScoreChip label="中风险" value={String(medium)} tone={medium > 0 ? 'warn' : undefined} />
            <ScoreChip label="工具自有映射" value={String(toolOwned)} />
            <ScoreChip
              label="敏感本机端口"
              value={sensitivePorts.length > 0 ? sensitivePorts.slice(0, 4).join(', ') + (sensitivePorts.length > 4 ? '…' : '') : '无'}
              tone={sensitivePorts.length > 0 ? 'warn' : undefined}
            />
          </div>
          {report.checked_at && (
            <div className="mt-1.5 text-[10px] text-slate-600" title={formatDateTime(report.checked_at)}>
              上次检查 {relativeTime(report.checked_at)}
              {report.public_ip ? ` · 公网 IP ${report.public_ip}` : ''}
              {vm.upnp_entries != null ? ` · UPnP 条目 ${vm.upnp_entries}` : ''}
            </div>
          )}
        </div>
      </div>

      {/* Recommendations + notes */}
      {(recs.length > 0 || notes.length > 0) && (
        <div className="grid grid-cols-1 gap-3 lg:grid-cols-2" data-testid="exposure-notes">
          {recs.length > 0 && (
            <div className="glass rounded-2xl p-3.5">
              <div className="mb-2 flex items-center gap-1.5 text-[12px] font-semibold text-slate-200">
                <Lightbulb size={13} className="text-amber-300" /> 加固建议
              </div>
              <ul className="flex flex-col gap-1.5 text-[11.5px] leading-relaxed text-slate-400">
                {recs.map((x, i) => (
                  <li key={i} className="flex gap-2">
                    <span className="mt-1.5 inline-block h-1 w-1 shrink-0 rounded-full bg-amber-300/80" />
                    <span>{x}</span>
                  </li>
                ))}
              </ul>
            </div>
          )}
          {notes.length > 0 && (
            <div className="glass rounded-2xl p-3.5">
              <div className="mb-2 flex items-center gap-1.5 text-[12px] font-semibold text-slate-200">
                <Info size={13} className="text-cyan-300" /> 说明
              </div>
              <ul className="flex flex-col gap-1.5 text-[11.5px] leading-relaxed text-slate-400">
                {notes.map((x, i) => (
                  <li key={i} className="flex gap-2">
                    <span className="mt-1.5 inline-block h-1 w-1 shrink-0 rounded-full bg-cyan-300/70" />
                    <span>{x}</span>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      )}

      {/* UPnP mappings risk table */}
      <section className="glass rounded-2xl p-3.5" data-testid="exposure-mappings-card">
        <div className="mb-2.5 flex flex-wrap items-center gap-2">
          <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-violet-300/25 bg-violet-400/10 text-violet-200">
            <Router size={15} />
          </span>
          <div className="min-w-0">
            <div className="text-[13px] font-semibold text-slate-100">路由器端口映射（UPnP）</div>
            <div className="truncate text-[10.5px] text-slate-500">
              {mappings.length} 条映射 · {mappings.filter((m) => m.listening === false).length} 条本机无监听（可能已失效）
            </div>
          </div>
        </div>
        {mappings.length === 0 ? (
          <div
            className="flex flex-col items-center gap-2 rounded-xl border border-emerald-300/20 bg-emerald-400/[0.04] px-3 py-6 text-center"
            data-testid="exposure-mappings-empty"
          >
            <div className="flex h-10 w-10 items-center justify-center rounded-full border border-emerald-300/25 bg-emerald-400/10 text-emerald-200">
              <ShieldCheck size={18} />
            </div>
            <div className="text-[12.5px] font-semibold text-emerald-100">光猫上没有端口映射</div>
            <div className="max-w-[420px] text-[11px] leading-relaxed text-slate-500">
              当前 UPnP 映射表为空，没有通过端口映射暴露到公网的内部服务；本机监听端口是否可达仍取决于光猫 DMZ/防火墙设置。
            </div>
          </div>
        ) : (
          <div className="touch-scroll overflow-x-auto rounded-xl border border-white/8">
            <table className="w-full min-w-[500px] table-fixed text-left text-[11px]" data-testid="exposure-mappings-table">
              <thead className="bg-ink-900/90 text-[10px] text-slate-500">
                <tr>
                  <th className="w-[52px] px-2 py-1.5 font-medium">协议</th>
                  <th className="w-[72px] px-2 py-1.5 font-medium">外部端口</th>
                  <th className="w-[110px] px-2 py-1.5 font-medium">内部目标</th>
                  <th className="px-2 py-1.5 font-medium">描述</th>
                  <th className="w-[92px] px-2 py-1.5 font-medium">标记</th>
                  <th className="w-[68px] px-2 py-1.5 font-medium">风险</th>
                  <th className="w-[34px] px-2 py-1.5 font-medium" />
                </tr>
              </thead>
              <tbody>
                {mappings.map((m, i) => (
                  <MappingRow key={`${m.protocol}-${m.external_port}-${i}`} m={m} />
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {/* Local listeners table */}
      <section className="glass rounded-2xl p-3.5" data-testid="exposure-listeners-card">
        <div className="mb-2.5 flex flex-wrap items-center gap-2">
          <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-amber-300/25 bg-amber-400/10 text-amber-200">
            <Radar size={15} />
          </span>
          <div className="min-w-0 flex-1">
            <div className="text-[13px] font-semibold text-slate-100">本机监听端口（x99）</div>
            <div className="truncate text-[10.5px] text-slate-500">
              是否公网可达取决于光猫端口映射 / DMZ / 防火墙，仅监听本机地址的服务不会直接暴露
            </div>
          </div>
          <span className="text-[10.5px] text-slate-500">
            共 {listeners.length} 个 · 敏感 {sensitivePorts.length} 个
          </span>
        </div>
        {listeners.length === 0 ? (
          <div className="rounded-xl border border-white/8 bg-white/[0.025] px-3 py-4 text-center text-[11px] text-slate-500">
            未发现本机监听端口
          </div>
        ) : (
          <div className="touch-scroll max-h-[300px] overflow-auto rounded-xl border border-white/8">
            <table className="w-full min-w-[480px] table-fixed text-left text-[11px]" data-testid="exposure-listeners-table">
              <thead className="sticky top-0 bg-ink-900/90 text-[10px] text-slate-500 backdrop-blur">
                <tr>
                  <th className="w-[54px] px-2 py-1.5 font-medium">协议</th>
                  <th className="w-[120px] px-2 py-1.5 font-medium">绑定地址</th>
                  <th className="w-[64px] px-2 py-1.5 font-medium">端口</th>
                  <th className="w-[104px] px-2 py-1.5 font-medium">服务</th>
                  <th className="w-[58px] px-2 py-1.5 font-medium">标记</th>
                  <th className="px-2 py-1.5 font-medium">说明</th>
                </tr>
              </thead>
              <tbody>
                {listeners.map((l, i) => (
                  <ListenerRow key={`${l.proto}-${l.bind}-${l.port}-${i}`} l={l} />
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </>
  )
}

function ScoreRing({ score, color }: { score: number | null; color: string }) {
  const pct = score ?? 0
  const r = 34
  const c = 2 * Math.PI * r
  return (
    <div className="relative flex h-[88px] w-[88px] shrink-0 items-center justify-center" data-testid="exposure-score">
      <svg viewBox="0 0 80 80" className="h-full w-full -rotate-90">
        <circle cx="40" cy="40" r={r} fill="none" stroke="rgb(148 163 184 / 0.16)" strokeWidth="6" />
        <circle
          cx="40"
          cy="40"
          r={r}
          fill="none"
          stroke={color}
          strokeWidth="6"
          strokeLinecap="round"
          strokeDasharray={c}
          strokeDashoffset={c * (1 - pct / 100)}
          style={{ transition: 'stroke-dashoffset 500ms ease' }}
        />
      </svg>
      <div className="absolute inset-0 flex flex-col items-center justify-center">
        <span className="font-mono text-[20px] leading-none font-semibold" style={{ color }}>
          {score ?? '—'}
        </span>
        <span className="mt-0.5 text-[9px] text-slate-500">风险分</span>
      </div>
    </div>
  )
}

function ScoreChip({ label, value, tone }: { label: string; value: string; tone?: 'warn' | 'bad' }) {
  return (
    <div className="rounded-lg border border-white/6 bg-white/[0.025] px-2 py-1">
      <div className="text-[9.5px] text-slate-500">{label}</div>
      <div
        className={[
          'truncate font-mono text-[11.5px]',
          tone === 'bad' ? 'text-rose-300' : tone === 'warn' ? 'text-amber-300' : 'text-slate-100',
        ].join(' ')}
        title={value}
      >
        {value}
      </div>
    </div>
  )
}

function MappingRow({ m }: { m: ExposureMapping }) {
  const [open, setOpen] = useState(false)
  const risk = securityRiskMeta(m.risk)
  const notes = Array.isArray(m.notes) ? m.notes : []
  const hasDetail = notes.length > 0 || Boolean(m.recommendation)
  return (
    <>
      <tr
        className={[
          'border-t border-white/5 align-top',
          m.risk === 'high' ? 'bg-rose-500/[0.04]' : m.risk === 'medium' ? 'bg-amber-400/[0.03]' : '',
          m.listening === false ? 'opacity-70' : '',
        ].join(' ')}
        data-testid="exposure-mapping-row"
        data-risk={m.risk ?? 'none'}
        data-listening={m.listening === false ? 'false' : 'true'}
      >
        <td className="px-2 py-2 font-mono text-[10px] uppercase text-slate-400">{m.protocol || '—'}</td>
        <td className="px-2 py-2 font-mono text-[11px] text-slate-100">{m.external_port ?? '—'}</td>
        <td className="truncate px-2 py-2 font-mono text-[10.5px] text-slate-300" title={`${m.internal_ip ?? ''}:${m.internal_port ?? ''}`}>
          {m.internal_ip || '—'}
          {m.internal_port != null ? `:${m.internal_port}` : ''}
        </td>
        <td className="px-2 py-2">
          <div className="truncate text-[11px] text-slate-300" title={m.description || ''}>
            {m.description || '—'}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-1">
            {m.owned ? (
              <span className="rounded bg-cyan-400/12 px-1.5 py-px text-[9px] text-cyan-200">自有</span>
            ) : (
              <span className="rounded bg-amber-400/12 px-1.5 py-px text-[9px] text-amber-200">外部</span>
            )}
            {m.tool_owned && (
              <span
                className="rounded bg-violet-400/15 px-1.5 py-px text-[9px] text-violet-200"
                title="P2P 穿透工具（Tailscale / ZeroTier 等）自动创建的映射"
              >
                P2P 工具
              </span>
            )}
            {m.listening === false ? (
              <span className="rounded bg-slate-400/15 px-1.5 py-px text-[9px] text-slate-400" title="本机当前没有进程监听该内部端口，映射可能已失效">
                无监听
              </span>
            ) : m.listening === true ? (
              <span className="rounded bg-emerald-400/12 px-1.5 py-px text-[9px] text-emerald-200" title="本机有进程监听该内部端口">
                有监听
              </span>
            ) : null}
          </div>
        </td>
        <td className="px-2 py-2">
          <span
            className="rounded-full px-2 py-0.5 text-[9.5px] font-medium"
            style={{ background: `${risk.color}1f`, color: risk.color }}
            title={RISK_LABELS[m.risk ?? 'none'] ?? m.risk}
          >
            {m.risk ?? 'none'}
          </span>
        </td>
        <td className="px-2 py-2 text-right">
          {hasDetail && (
            <button
              type="button"
              onClick={() => setOpen((v) => !v)}
              aria-label="映射详情"
              aria-expanded={open}
              data-testid="exposure-mapping-detail-toggle"
              className="rounded-md p-1 text-slate-500 hover:bg-white/[0.06] hover:text-cyan-200"
            >
              {open ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
            </button>
          )}
        </td>
      </tr>
      {open && hasDetail && (
        <tr className="border-t border-white/5 bg-ink-950/40">
          <td colSpan={7} className="px-3 py-2" data-testid="exposure-mapping-detail">
            {notes.length > 0 && (
              <ul className="flex flex-col gap-1 text-[10.5px] leading-relaxed text-slate-400">
                {notes.map((n, i) => (
                  <li key={i} className="flex gap-1.5">
                    <Info size={11} className="mt-0.5 shrink-0 text-slate-500" />
                    <span>{n}</span>
                  </li>
                ))}
              </ul>
            )}
            {m.recommendation && (
              <div className="mt-1 flex gap-1.5 text-[10.5px] leading-relaxed text-amber-200/90">
                <Lightbulb size={11} className="mt-0.5 shrink-0 text-amber-300" />
                <span>{m.recommendation}</span>
              </div>
            )}
          </td>
        </tr>
      )}
    </>
  )
}

function ListenerRow({ l }: { l: ExposureLocalListener }) {
  return (
    <tr
      className={['border-t border-white/5', l.sensitive ? 'bg-rose-500/[0.045]' : ''].join(' ')}
      data-testid="exposure-listener-row"
      data-sensitive={l.sensitive ? 'true' : 'false'}
      data-port={l.port}
    >
      <td className="px-2 py-1.5 font-mono text-[10px] uppercase text-slate-400">{l.proto || '—'}</td>
      <td className="truncate px-2 py-1.5 font-mono text-[10.5px] text-slate-300" title={l.bind || ''}>
        {l.bind || '—'}
      </td>
      <td className="px-2 py-1.5 font-mono text-[11px]">
        <span className={l.sensitive ? 'font-semibold text-rose-200' : 'text-slate-200'}>{l.port}</span>
      </td>
      <td className="truncate px-2 py-1.5 text-[10.5px] text-slate-400" title={l.service || ''}>
        {l.service || '—'}
      </td>
      <td className="px-2 py-1.5">
        {l.sensitive ? (
          <span
            className="inline-flex items-center gap-0.5 rounded bg-rose-400/15 px-1.5 py-px text-[9px] text-rose-200"
            title="敏感服务端口，建议仅监听本机/Tailscale 或防火墙限制"
          >
            <Lock size={8} /> 敏感
          </span>
        ) : (
          <span className="text-[9.5px] text-slate-600">—</span>
        )}
      </td>
      <td className="truncate px-2 py-1.5 text-[10px] text-slate-500" title={l.note || ''}>
        {l.note || '—'}
      </td>
    </tr>
  )
}
