import { useMemo, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { AnimatePresence, motion } from 'framer-motion'
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Globe2,
  Info,
  Lightbulb,
  LoaderCircle,
  Lock,
  Network,
  Play,
  RefreshCw,
  Wifi,
} from 'lucide-react'
import { runIpv6Check } from '../api/client'
import type { Ipv6DeviceInfo, Ipv6Listener, Ipv6MetricsResponse } from '../api/types'
import { useIpv6MetricsQuery } from '../hooks/queries'
import { ipv6RiskMeta, mmddhhmm, SENSITIVE_PORTS } from '../lib/phase2'
import { BackendNotReadyCard, isBackendNotReady, isBackendUnavailable, phase2ErrorText } from './Phase2Common'
import { useToast } from './Toast'

export function Ipv6View() {
  const toast = useToast()
  const queryClient = useQueryClient()
  const query = useIpv6MetricsQuery()
  const checkMutation = useMutation({
    mutationFn: () => runIpv6Check(),
    onSuccess: (res) => {
      queryClient.setQueryData(['ipv6-metrics'], res)
      toast.push('IPv6 检查完成', 'success')
    },
    onError: (err) => {
      if (isBackendNotReady(err) || isBackendUnavailable(err)) toast.push('IPv6 观测后端尚未就绪', 'warn')
      else toast.push(err instanceof Error ? err.message : 'IPv6 检查失败', 'warn')
    },
  })

  const data = query.data
  const notReady = query.isError && (isBackendNotReady(query.error) || isBackendUnavailable(query.error))
  const unavailable = data && data.available === false
  const busy = checkMutation.isPending || query.isFetching

  return (
    <div className="flex h-full min-h-0 flex-col gap-3 overflow-y-auto pr-0.5 [&>*]:shrink-0" data-testid="ipv6-view">
      {/* Header */}
      <div className="glass flex flex-wrap items-center gap-3 rounded-2xl px-4 py-3">
        <div className="flex min-w-0 items-center gap-2.5">
          <span className="flex h-9 w-9 items-center justify-center rounded-xl border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
            <Globe2 size={17} />
          </span>
          <div className="min-w-0">
            <div className="text-[14px] font-semibold text-slate-100">IPv6 观测</div>
            <div className="truncate text-[11px] text-slate-500">
              主机全局 IPv6、通配监听与局域网设备 IPv6 暴露面
            </div>
          </div>
        </div>
        <div className="ml-auto flex items-center gap-2">
          {data?.checked_at && (
            <span className="hidden text-[10.5px] text-slate-600 sm:inline">
              上次检查 {mmddhhmm(data.checked_at)}
              {data.interval_sec ? ` · 每 ${data.interval_sec}s 自动刷新` : ''}
            </span>
          )}
          <button
            type="button"
            onClick={() => checkMutation.mutate()}
            disabled={busy}
            data-testid="ipv6-check-now"
            className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-3 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-50"
          >
            {checkMutation.isPending ? <LoaderCircle size={13} className="animate-spin" /> : <Play size={13} />}
            {checkMutation.isPending ? '检查中…' : '立即检查'}
          </button>
          <button
            type="button"
            onClick={() => void query.refetch()}
            disabled={query.isFetching}
            aria-label="刷新"
            title="刷新"
            className="rounded-lg border border-white/8 bg-white/[0.03] p-1.5 text-slate-400 hover:border-cyan-300/35 hover:text-cyan-200 disabled:opacity-50"
          >
            <RefreshCw size={12} className={query.isFetching ? 'animate-spin' : ''} />
          </button>
        </div>
      </div>

      {query.isLoading ? (
        <div className="flex flex-col gap-3">
          <div className="glass h-[96px] animate-pulse rounded-2xl opacity-60" />
          <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
            <div className="glass h-[220px] animate-pulse rounded-2xl opacity-60" />
            <div className="glass h-[220px] animate-pulse rounded-2xl opacity-60" />
          </div>
        </div>
      ) : notReady ? (
        <BackendNotReadyCard
          title="Phase 2 后端尚未就绪"
          text={phase2ErrorText(query.error)}
          onRetry={() => void query.refetch()}
          testId="ipv6-not-ready"
        />
      ) : query.isError ? (
        <BackendNotReadyCard
          title="读取 IPv6 观测数据失败"
          text={phase2ErrorText(query.error)}
          onRetry={() => void query.refetch()}
          testId="ipv6-error"
          tone="error"
        />
      ) : !data ? null : unavailable ? (
        <UnavailableCard data={data} />
      ) : (
        <Ipv6Body data={data} />
      )}
    </div>
  )
}

function UnavailableCard({ data }: { data: Ipv6MetricsResponse }) {
  return (
    <div className="glass flex flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center" data-testid="ipv6-unavailable">
      <div className="flex h-12 w-12 items-center justify-center rounded-full border border-slate-300/25 bg-slate-400/10 text-slate-300">
        <Globe2 size={22} />
      </div>
      <div className="text-[14px] font-semibold text-slate-100">IPv6 观测当前不可用</div>
      <div className="max-w-[480px] text-[12px] leading-relaxed text-slate-400">
        {data.reason || '后端未能读取本机 IPv6 信息（可能未启用 IPv6 或缺少权限）。'}
      </div>
      <div className="text-[10.5px] text-slate-600">
        该功能为可选增强，不影响局域网发现与其它监控。
        {data.checked_at ? ` · 上次检查 ${mmddhhmm(data.checked_at)}` : ''}
      </div>
    </div>
  )
}

function Ipv6Body({ data }: { data: Ipv6MetricsResponse }) {
  const summary = data.summary ?? {}
  const host = data.host ?? {}
  const risk = ipv6RiskMeta(summary.exposed_risk)
  const RiskIcon = risk.icon
  const devices = data.devices ?? []
  const listeners = useMemo(
    () => [...(host.listening ?? [])].sort((a, b) => a.port - b.port || a.proto.localeCompare(b.proto)),
    [host.listening],
  )
  const wildcardCount =
    summary.wildcard_v6_listeners ??
    host.listening_wildcard_count ??
    listeners.filter((l) => isWildcardListener(l)).length
  const neighbors = data.neighbors_without_device ?? []
  const notes = data.notes ?? []
  const recs = data.recommendations ?? []
  const globalAddrs = host.global_ips ?? (host.addresses ?? []).filter((a) => a.scope === 'global').map((a) => a.addr)

  return (
    <>
      {/* Risk banner */}
      <div
        className={`flex flex-wrap items-center gap-3 rounded-2xl border px-4 py-3 ${risk.bg} ${risk.border}`}
        data-testid="ipv6-risk-banner"
        data-risk={summary.exposed_risk ?? 'none'}
      >
        <span
          className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border"
          style={{ borderColor: `${risk.color}55`, background: `${risk.color}18`, color: risk.color }}
        >
          <RiskIcon size={19} />
        </span>
        <div className="min-w-0">
          <div className="flex items-center gap-2">
            <span className="text-[14px] font-semibold" style={{ color: risk.color }}>
              暴露风险：{risk.label}
            </span>
            <span className="rounded bg-white/[0.06] px-1.5 py-px font-mono text-[10px] text-slate-400">
              {summary.exposed_risk ?? 'none'}
            </span>
          </div>
          <div className="mt-0.5 text-[11px] text-slate-400">
            有全局 IPv6 的设备 <span className="font-mono text-slate-200">{summary.devices_with_global ?? 0}</span> 台 ·
            有 link-local 的设备 <span className="font-mono text-slate-200">{summary.devices_with_link_local ?? 0}</span> 台 ·
            通配 IPv6 监听端口 <span className="font-mono text-slate-200">{wildcardCount}</span> 个
          </div>
        </div>
        <div className="ml-auto hidden items-center gap-1.5 text-[10.5px] text-slate-500 md:flex">
          {data.checked_at && <span>上次检查 {mmddhhmm(data.checked_at)}</span>}
          {data.interval_sec && <span>· 每 {Math.round(data.interval_sec / 60) || data.interval_sec} {data.interval_sec >= 60 ? '分钟' : '秒'}自动刷新</span>}
        </div>
      </div>

      {/* Notes and recommendations */}
      {(notes.length > 0 || recs.length > 0) && (
        <div className="grid grid-cols-1 gap-3 lg:grid-cols-2" data-testid="ipv6-notes">
          {notes.length > 0 && (
            <div className="glass rounded-2xl p-3.5">
              <div className="mb-2 flex items-center gap-1.5 text-[12px] font-semibold text-slate-200">
                <Info size={13} className="text-cyan-300" /> 观测说明
              </div>
              <ul className="flex flex-col gap-1.5 text-[11.5px] leading-relaxed text-slate-400">
                {notes.map((n, i) => (
                  <li key={i} className="flex gap-2">
                    <span className="mt-1.5 inline-block h-1 w-1 shrink-0 rounded-full bg-cyan-300/70" />
                    <span>{n}</span>
                  </li>
                ))}
              </ul>
            </div>
          )}
          {recs.length > 0 && (
            <div className="glass rounded-2xl p-3.5">
              <div className="mb-2 flex items-center gap-1.5 text-[12px] font-semibold text-slate-200">
                <Lightbulb size={13} className="text-amber-300" /> 加固建议
              </div>
              <ul className="flex flex-col gap-1.5 text-[11.5px] leading-relaxed text-slate-400">
                {recs.map((r, i) => (
                  <li key={i} className="flex gap-2">
                    <span className="mt-1.5 inline-block h-1 w-1 shrink-0 rounded-full bg-amber-300/80" />
                    <span>{r}</span>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      )}

      <div className="grid grid-cols-1 gap-3 xl:grid-cols-2">
        {/* Host IPv6 */}
        <section className="glass rounded-2xl p-3.5" data-testid="ipv6-host-card">
          <div className="mb-3 flex items-center gap-2">
            <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
              <Network size={15} />
            </span>
            <div className="min-w-0 flex-1">
              <div className="text-[13px] font-semibold text-slate-100">主机 IPv6（x99）</div>
              <div className="truncate text-[10.5px] text-slate-500">本机全局地址与 IPv6 监听端口</div>
            </div>
            {host.global_available ? (
              <span
                className="flex shrink-0 items-center gap-1 rounded-full border border-emerald-300/30 bg-emerald-400/12 px-2 py-0.5 text-[10.5px] text-emerald-200"
                data-testid="ipv6-global-badge"
              >
                <CheckCircle2 size={11} /> 已获得全局 IPv6
              </span>
            ) : (
              <span
                className="flex shrink-0 items-center gap-1 rounded-full border border-slate-300/25 bg-slate-400/12 px-2 py-0.5 text-[10.5px] text-slate-300"
                data-testid="ipv6-global-badge"
              >
                <Info size={11} /> 无全局 IPv6
              </span>
            )}
          </div>

          <div className="mb-3">
            <div className="mb-1 text-[10.5px] text-slate-500">全局地址</div>
            {globalAddrs.length > 0 ? (
              <div className="flex flex-wrap gap-1.5" data-testid="ipv6-global-ips">
                {globalAddrs.map((ip) => (
                  <span
                    key={ip}
                    className="rounded-lg border border-emerald-300/20 bg-emerald-400/[0.07] px-2 py-1 font-mono text-[10.5px] text-emerald-100"
                  >
                    {ip}
                  </span>
                ))}
              </div>
            ) : (
              <div className="rounded-lg border border-white/8 bg-white/[0.025] px-2.5 py-2 text-[11px] leading-relaxed text-slate-500">
                本机未获得全局 IPv6 地址（仅有 link-local / ULA 时，公网无法直接访问本机；暴露面较小）。
                {(host.addresses ?? []).filter((a) => a.scope && a.scope !== 'global').length > 0 && (
                  <span className="mt-1 block font-mono text-[10px] text-slate-600">
                    {(host.addresses ?? [])
                      .filter((a) => a.scope && a.scope !== 'global')
                      .slice(0, 4)
                      .map((a) => `${a.iface}: ${a.addr}`)
                      .join(' · ')}
                  </span>
                )}
              </div>
            )}
          </div>

          <div>
            <div className="mb-1 flex items-center justify-between">
              <span className="text-[10.5px] text-slate-500">IPv6 监听端口</span>
              <span className="text-[10px] text-slate-600">
                共 {listeners.length} 个 · 通配 {wildcardCount} 个
              </span>
            </div>
            {listeners.length === 0 ? (
              <div className="rounded-lg border border-white/8 bg-white/[0.025] px-2.5 py-3 text-center text-[11px] text-slate-500">
                未发现 IPv6 监听端口
              </div>
            ) : (
              <div className="max-h-[230px] overflow-y-auto rounded-xl border border-white/8">
                <table className="w-full table-fixed text-left text-[11px]" data-testid="ipv6-listeners">
                  <thead className="sticky top-0 bg-ink-900/90 text-[10px] text-slate-500 backdrop-blur">
                    <tr>
                      <th className="w-[44px] px-2 py-1.5 font-medium">协议</th>
                      <th className="px-2 py-1.5 font-medium">绑定地址</th>
                      <th className="w-[64px] px-2 py-1.5 text-right font-medium">端口</th>
                      <th className="w-[76px] px-2 py-1.5 text-right font-medium">标记</th>
                    </tr>
                  </thead>
                  <tbody>
                    {listeners.map((l, i) => (
                      <ListenerRow key={`${l.proto}-${l.bind || ''}-${l.port}-${i}`} l={l} />
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </section>

        {/* Devices IPv6 */}
        <section className="glass flex min-w-0 flex-col rounded-2xl p-3.5" data-testid="ipv6-devices-card">
          <div className="mb-3 flex items-center gap-2">
            <span className="flex h-8 w-8 items-center justify-center rounded-lg border border-violet-300/25 bg-violet-400/10 text-violet-200">
              <Wifi size={15} />
            </span>
            <div className="min-w-0 flex-1">
              <div className="text-[13px] font-semibold text-slate-100">设备 IPv6</div>
              <div className="truncate text-[10.5px] text-slate-500">
                {devices.length} 台局域网设备的 IPv6 地址情况
              </div>
            </div>
          </div>
          {devices.length === 0 ? (
            <div className="rounded-lg border border-white/8 bg-white/[0.025] px-2.5 py-4 text-center text-[11px] text-slate-500">
              尚未发现带 IPv6 地址的设备
            </div>
          ) : (
            <div className="max-h-[330px] overflow-y-auto rounded-xl border border-white/8">
              <table className="w-full table-fixed text-left text-[11px]" data-testid="ipv6-devices-table">
                <thead className="sticky top-0 bg-ink-900/90 text-[10px] text-slate-500 backdrop-blur">
                  <tr>
                    <th className="px-2 py-1.5 font-medium">设备</th>
                    <th className="w-[92px] px-2 py-1.5 font-medium">LAN IP</th>
                    <th className="w-[86px] px-2 py-1.5 font-medium">Link-local</th>
                    <th className="w-[86px] px-2 py-1.5 font-medium">Global</th>
                    <th className="w-[62px] px-2 py-1.5 font-medium">ULA</th>
                  </tr>
                </thead>
                <tbody>
                  {devices.map((d) => (
                    <DeviceRow key={`${d.device_id}-${d.mac ?? ''}`} d={d} />
                  ))}
                </tbody>
              </table>
            </div>
          )}
          <NeighborsFold neighbors={neighbors} />
        </section>
      </div>
    </>
  )
}

/** Wildcard when the backend flag says so, or bind is "[::]" / "::" (older shapes). */
function isWildcardListener(l: Ipv6Listener): boolean {
  if (typeof l.wildcard === 'boolean') return l.wildcard
  const bind = (l.bind ?? '').trim()
  return bind === '[::]' || bind === '::' || bind === '0.0.0.0' || bind === '*'
}

function ListenerRow({ l }: { l: Ipv6Listener }) {
  const sensitive = SENSITIVE_PORTS.has(l.port)
  const wildcard = isWildcardListener(l)
  return (
    <tr
      className={[
        'border-t border-white/5',
        wildcard ? 'bg-amber-400/[0.045]' : '',
      ].join(' ')}
      data-wildcard={wildcard ? 'true' : 'false'}
      data-port={l.port}
    >
      <td className="px-2 py-1.5 font-mono text-[10px] text-slate-400 uppercase">{l.proto || '—'}</td>
      <td className="truncate px-2 py-1.5 font-mono text-[10.5px] text-slate-300" title={l.bind || ''}>
        {l.bind || (wildcard ? '[::]' : '—')}
      </td>
      <td className="px-2 py-1.5 text-right font-mono text-[11px]">
        <span className={wildcard ? 'font-semibold text-amber-200' : 'text-slate-200'}>{l.port}</span>
      </td>
      <td className="px-2 py-1.5 text-right">
        <span className="inline-flex items-center gap-1">
          {wildcard && (
            <span
              className="rounded bg-amber-400/15 px-1.5 py-px text-[9px] text-amber-200"
              title="监听所有 IPv6 地址（::），若本机有全局 IPv6 则可被公网访问"
            >
              通配
            </span>
          )}
          {sensitive && (
            <span
              className="inline-flex items-center gap-0.5 rounded bg-rose-400/15 px-1.5 py-px text-[9px] text-rose-200"
              title="敏感服务端口，建议仅监听本机 / 防火墙限制"
            >
              <Lock size={8} /> 敏感
            </span>
          )}
        </span>
      </td>
    </tr>
  )
}

function DeviceRow({ d }: { d: Ipv6DeviceInfo }) {
  const [open, setOpen] = useState(false)
  const ll = Array.isArray(d.link_local) ? d.link_local : []
  const global = Array.isArray(d.global) ? d.global : []
  const ula = Array.isArray(d.ula) ? d.ula : []
  const name = d.name || `设备 #${d.device_id}`
  return (
    <>
      <tr
        className={['border-t border-white/5', global.length > 0 ? 'bg-rose-500/[0.035]' : ''].join(' ')}
        data-device-id={d.device_id}
        data-has-global={global.length > 0 ? 'true' : 'false'}
      >
        <td className="px-2 py-1.5">
          <div className="flex items-center gap-1.5">
            <span className="truncate text-slate-200" title={name}>
              {name}
            </span>
            {global.length > 0 && (
              <span className="shrink-0 rounded bg-rose-400/15 px-1 py-px text-[9px] text-rose-200">全局</span>
            )}
          </div>
        </td>
        <td className="truncate px-2 py-1.5 font-mono text-[10.5px] text-slate-400">{d.ip || '—'}</td>
        <td className="px-2 py-1.5">
          {ll.length > 0 ? (
            <button
              type="button"
              onClick={() => setOpen((v) => !v)}
              className="flex items-center gap-1 font-mono text-[10.5px] text-slate-300 hover:text-cyan-200"
              data-testid="ipv6-ll-toggle"
              aria-expanded={open}
            >
              {ll.length} 个
              {open ? <ChevronDown size={11} /> : <ChevronRight size={11} />}
            </button>
          ) : (
            <span className="text-[10.5px] text-slate-600">—</span>
          )}
        </td>
        <td className="px-2 py-1.5">
          {global.length > 0 ? (
            <span className="font-mono text-[10.5px] text-rose-200" title={global.join('\n')}>
              {global.length} 个
            </span>
          ) : (
            <span className="text-[10.5px] text-slate-600">—</span>
          )}
        </td>
        <td className="px-2 py-1.5">
          {ula.length > 0 ? (
            <span className="font-mono text-[10.5px] text-slate-300" title={ula.join('\n')}>
              {ula.length} 个
            </span>
          ) : (
            <span className="text-[10.5px] text-slate-600">—</span>
          )}
        </td>
      </tr>
      {open && ll.length > 0 && (
        <tr className="border-t border-white/5 bg-ink-950/40">
          <td colSpan={5} className="px-2 py-1.5">
            <div className="flex flex-col gap-0.5 font-mono text-[10px] text-slate-400">
              {ll.map((a) => (
                <span key={a}>{a}</span>
              ))}
              {global.map((a) => (
                <span key={a} className="text-rose-200/90">
                  {a} <span className="text-[9px] text-rose-300/70">(global)</span>
                </span>
              ))}
              {ula.map((a) => (
                <span key={a}>{a}</span>
              ))}
            </div>
          </td>
        </tr>
      )}
    </>
  )
}

function NeighborsFold({ neighbors }: { neighbors: { mac?: string; addr: string }[] }) {
  const [open, setOpen] = useState(false)
  if (neighbors.length === 0) return null
  return (
    <div className="mt-2.5" data-testid="ipv6-neighbors">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="flex w-full items-center gap-1.5 rounded-lg border border-white/6 bg-white/[0.02] px-2.5 py-1.5 text-left text-[11px] text-slate-400 hover:border-white/12 hover:text-slate-200"
        aria-expanded={open}
      >
        {open ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
        未匹配到设备的 IPv6 邻居（{neighbors.length}）
        <span className="ml-auto text-[10px] text-slate-600">不在设备台账中的邻居表条目</span>
      </button>
      <AnimatePresence initial={false}>
        {open && (
          <motion.div
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: 'auto', opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            className="overflow-hidden"
          >
            <div className="mt-1.5 flex flex-col gap-1 rounded-lg border border-white/6 bg-white/[0.02] px-2.5 py-2 font-mono text-[10px] text-slate-400">
              {neighbors.map((n, i) => (
                <div key={`${n.addr}-${i}`} className="flex flex-wrap gap-x-2">
                  <span className="text-slate-300">{n.addr}</span>
                  <span className="text-slate-600">{n.mac || '无 MAC'}</span>
                </div>
              ))}
            </div>
          </motion.div>
        )}
      </AnimatePresence>
    </div>
  )
}
