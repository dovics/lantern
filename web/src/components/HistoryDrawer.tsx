import { useEffect, useMemo } from 'react'
import { motion } from 'framer-motion'
import {
  ArrowDownRight,
  ArrowUpRight,
  Clock,
  History,
  Network,
  RefreshCw,
  Unplug,
  Wifi,
  X,
} from 'lucide-react'
import type { Device, DeviceEvent } from '../api/types'
import { useDeviceEventsQuery, useDeviceIPsQuery } from '../hooks/queries'
import { MOCK_EVENTS, MOCK_IPS } from '../lib/mock'
import {
  deviceExtras,
  deviceMeta,
  formatDateTime,
  formatDuration,
  formatTime,
  isSelf,
  isTailnet,
  osLabel,
  relativeTime,
  typeHintText,
} from '../lib/deviceMeta'
import { SelfBadge } from './SelfBadge'

interface HistoryDrawerProps {
  device: Device | null
  demo?: boolean
  onClose: () => void
}

const EVENT_META: Record<string, { label: string; color: string; dot: string; Icon: typeof Wifi }> = {
  online: { label: '上线', color: 'text-emerald-300', dot: 'bg-emerald-400', Icon: ArrowUpRight },
  offline: { label: '离线', color: 'text-slate-300', dot: 'bg-slate-500', Icon: ArrowDownRight },
  ip_change: { label: 'IP 变更', color: 'text-cyan-300', dot: 'bg-cyan-400', Icon: Network },
  seen: { label: '首次发现', color: 'text-violet-300', dot: 'bg-violet-400', Icon: Clock },
  note: { label: '备注', color: 'text-slate-300', dot: 'bg-slate-400', Icon: Clock },
}

function eventMeta(kind: string) {
  return EVENT_META[kind] ?? { label: kind, color: 'text-slate-300', dot: 'bg-slate-400', Icon: Clock }
}

function ipChangeDetail(ev: DeviceEvent): string {
  if (ev.detail) return ev.detail
  if (!ev.meta) return ''
  try {
    const m = JSON.parse(ev.meta) as { old_ip?: string; ip?: string }
    if (m.old_ip || m.ip) return `${m.old_ip ?? '?'} → ${m.ip ?? '?'}`
  } catch {
    /* ignore malformed meta */
  }
  return ''
}

/** Slide-over showing a device's stats, IP history and paginated event timeline. */
export function HistoryDrawer({ device, demo, onClose }: HistoryDrawerProps) {
  const id = device?.id ?? null
  // In demo mode (backend unreachable) skip the API and use bundled fixtures.
  const queryId = demo ? null : id
  const eventsQuery = useDeviceEventsQuery(queryId)
  const {
    data: realIps,
    isLoading: ipsLoadingRaw,
    isError: ipsErrorRaw,
  } = useDeviceIPsQuery(queryId)
  const ipsLoading = demo ? false : ipsLoadingRaw
  const ipsError = demo ? false : ipsErrorRaw
  const ips = demo ? (id != null ? (MOCK_IPS[id] ?? []) : []) : realIps

  useEffect(() => {
    if (!device) return
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && onClose()
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [device, onClose])

  const events = useMemo(() => {
    if (demo && id != null) return MOCK_EVENTS[id] ?? []
    const pages = eventsQuery.data?.pages ?? []
    const seen = new Set<number>()
    const out: DeviceEvent[] = []
    for (const p of pages) {
      for (const ev of p.events) {
        if (seen.has(ev.id)) continue
        seen.add(ev.id)
        out.push(ev)
      }
    }
    return out.sort((a, b) => b.occurred_at - a.occurred_at || b.id - a.id)
  }, [demo, id, eventsQuery.data])

  const loading = demo ? false : eventsQuery.isLoading
  const error = demo ? false : eventsQuery.isError
  const total = demo ? events.length : (eventsQuery.data?.pages[0]?.total ?? events.length)

  if (!device) return null

  const currentUptime =
    device.current_uptime_seconds ??
    (device.online && device.online_since ? Math.max(0, Math.floor(Date.now() / 1000) - device.online_since) : 0)
  const totalUptime = device.uptime_seconds ?? 0
  const hasMore = !demo && eventsQuery.hasNextPage
  const isFetching = demo ? false : eventsQuery.isFetching

  return (
    <div
      className="fixed inset-0 z-[800] flex justify-end bg-black/45 backdrop-blur-[2px]"
      onMouseDown={(e) => e.target === e.currentTarget && onClose()}
      role="dialog"
      aria-modal="true"
      aria-label="设备在线历史"
    >
      <motion.aside
        initial={{ x: 32, opacity: 0 }}
        animate={{ x: 0, opacity: 1 }}
        transition={{ duration: 0.2, ease: 'easeOut' }}
        className="glass-strong flex h-full w-full max-w-[min(440px,100vw)] flex-col md:max-w-[440px]"
      >
        <div className="flex items-center justify-between gap-2 border-b border-white/8 px-4 py-3.5 md:px-5 md:py-4">
          <div className="min-w-0">
            <div className="flex items-center gap-2 text-[14px] font-semibold text-slate-100">
              <History size={16} className="text-cyan-300" />
              在线历史
            </div>
            <div className="mt-0.5 truncate font-mono text-[11px] text-slate-500">
              {isSelf(device) && <SelfBadge className="mr-1.5 align-middle" />}
              {device.name || device.hostname || device.ip}
              {device.mac ? ` · ${device.mac}` : ''}
              {isTailnet(device) ? ` · Tailscale${osLabel(device.os) ? ` · ${osLabel(device.os)}` : ''}` : ''}
            </div>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="flex h-10 w-10 shrink-0 items-center justify-center rounded-lg text-slate-400 hover:bg-white/10 hover:text-slate-100 md:h-auto md:w-auto md:p-1.5"
            aria-label="关闭历史抽屉"
          >
            <X size={16} />
          </button>
        </div>

        <div className="flex-1 overflow-y-auto px-4 py-4 md:px-5">
          {/* Stats */}
          <div className="mb-4 grid grid-cols-2 gap-2.5">
            <Stat
              label="当前状态"
              value={device.online ? '在线' : '离线'}
              accent={device.online ? 'text-emerald-300' : 'text-slate-400'}
            />
            <Stat
              label="当前在线时长"
              value={device.online ? formatDuration(currentUptime) : '—'}
              accent={device.online ? 'text-cyan-200' : 'text-slate-500'}
            />
            <Stat label="累计在线" value={formatDuration(totalUptime)} />
            <Stat label="掉线次数" value={`${device.disconnects ?? 0} 次`} />
            <Stat label="首次发现" value={relativeTime(device.first_seen)} sub={formatTime(device.first_seen)} />
            <Stat
              label={device.online ? '本次上线' : '最近在线'}
              value={
                device.online
                  ? relativeTime(device.online_since || device.last_seen)
                  : relativeTime(device.last_seen)
              }
              sub={formatTime(device.online ? device.online_since || device.last_seen : device.last_seen)}
            />
            <Stat
              label={isTailnet(device) ? '网络 / 系统' : '厂商'}
              value={isTailnet(device) ? `Tailscale${osLabel(device.os) ? ` · ${osLabel(device.os)}` : ''}` : device.vendor || '未知'}
            />
            <Stat
              label="IP / 类型"
              value={device.ip || '—'}
              sub={`${deviceMeta(device.type).label}${device.type_source === 'manual' ? '（手动指定）' : ''}`}
              mono
            />
            {isTailnet(device) && (
              <Stat
                label="Tailnet"
                value={device.tailnet_dns_name || device.tailnet_id || '—'}
                sub={[device.exit_node ? 'Exit Node' : '', device.tags?.join(' ') || ''].filter(Boolean).join(' · ') || undefined}
                mono
              />
            )}
          </div>

          {/* Classification details (optional fields from the classify backend) */}
          {(() => {
            const hint = typeHintText(device)
            const extras = deviceExtras(device)
            if (!hint && extras.length === 0) return null
            return (
              <div
                className="mb-4 rounded-xl border border-white/8 bg-white/[0.03] px-3 py-2.5 text-[11px] leading-relaxed"
                data-testid="history-classify"
              >
                {device.type_source === 'manual' ? (
                  <div className="text-cyan-200/90">设备类型：手动指定</div>
                ) : hint ? (
                  <div className="text-slate-400">
                    <span className="text-slate-500">类型依据：</span>
                    <span className="text-slate-300">{hint}</span>
                  </div>
                ) : null}
                {extras.length > 0 && (
                  <div className="mt-1 flex flex-wrap gap-x-3 gap-y-1 text-slate-400">
                    {extras.map((x) => (
                      <span key={x}>{x}</span>
                    ))}
                  </div>
                )}
              </div>
            )
          })()}

          {/* IP history */}
          <div className="mb-5">
            <div className="mb-2 flex items-center gap-1.5 text-[11.5px] font-medium text-slate-400">
              <Network size={13} className="text-cyan-300" />
              IP 历史
              {ips && ips.length > 0 && <span className="text-slate-600">（{ips.length}）</span>}
            </div>
            {ipsLoading && <div className="text-[11.5px] text-slate-500">加载 IP 历史…</div>}
            {ipsError && (
              <div className="text-[11.5px] text-slate-500">
                {demo ? '演示模式：无 IP 历史数据' : '无法读取 IP 历史'}
              </div>
            )}
            {!ipsLoading && !ipsError && (
              <div className="flex flex-col gap-1.5">
                {(ips ?? []).length === 0 ? (
                  <div className="rounded-xl border border-white/8 bg-white/[0.03] px-3 py-2.5 text-[11.5px] text-slate-500">
                    暂无 IP 历史
                  </div>
                ) : (
                  ips!.map((entry) => (
                    <div
                      key={entry.ip}
                      className="flex items-center justify-between rounded-xl border border-white/8 bg-white/[0.03] px-3 py-2"
                    >
                      <div className="flex items-center gap-2">
                        <span className="font-mono text-[12px] text-slate-200">{entry.ip}</span>
                        {entry.ip === device.ip && (
                          <span className="rounded bg-emerald-400/15 px-1.5 py-px text-[9.5px] text-emerald-300">当前</span>
                        )}
                      </div>
                      <div className="text-right text-[10.5px] text-slate-500">
                        <div title={formatDateTime(entry.first_seen)}>首次 {formatTime(entry.first_seen)}</div>
                        <div title={formatDateTime(entry.last_seen)}>最近 {relativeTime(entry.last_seen)}</div>
                      </div>
                    </div>
                  ))
                )}
              </div>
            )}
          </div>

          {/* Event timeline */}
          <div className="mb-2 flex items-center justify-between">
            <div className="flex items-center gap-1.5 text-[11.5px] font-medium text-slate-400">
              <Clock size={13} className="text-cyan-300" />
              事件时间线
              {total > 0 && <span className="text-slate-600">（{events.length} / {total}）</span>}
            </div>
            <button
              type="button"
              onClick={() => !demo && void eventsQuery.refetch()}
              className="rounded-lg p-1 text-slate-500 hover:bg-white/8 hover:text-cyan-200"
              title="刷新事件"
              aria-label="刷新事件"
            >
              <RefreshCw size={12} className={isFetching ? 'animate-spin' : ''} />
            </button>
          </div>

          {loading && (
            <div className="flex items-center gap-2 text-[12px] text-slate-500">
              <RefreshCw size={13} className="animate-spin" /> 加载事件…
            </div>
          )}
          {error && (
            <div className="rounded-xl border border-white/8 bg-white/[0.03] px-4 py-5 text-[12px] leading-relaxed text-slate-500">
              无法读取历史事件（后端不可达）。
            </div>
          )}
          {!loading && !error && events.length === 0 && (
            <div className="rounded-xl border border-white/8 bg-white/[0.03] px-4 py-5 text-[12px] leading-relaxed text-slate-500">
              暂无历史事件。上线 / 下线 / IP 变更记录会在探活轮次中写入。
            </div>
          )}
          {!loading && !error && events.length > 0 && (
            <ol className="relative ml-2 border-l border-white/10 pl-4">
              {events.map((ev) => {
                const m = eventMeta(ev.kind)
                const Icon = m.Icon
                const detail = ev.kind === 'ip_change' ? ipChangeDetail(ev) : ev.detail
                return (
                  <li key={ev.id} className="relative pb-4 last:pb-0">
                    <span
                      className={`absolute top-1.5 -left-[21px] h-2 w-2 rounded-full ring-2 ring-ink-900 ${m.dot}`}
                    />
                    <div className="flex items-center gap-1.5 text-[12px]">
                      <Icon size={12} className={m.color} />
                      <span className={m.color}>{m.label}</span>
                      {detail ? <span className="text-slate-500">· {detail}</span> : null}
                    </div>
                    <div className="font-mono text-[10.5px] text-slate-600" title={formatDateTime(ev.occurred_at)}>
                      {formatDateTime(ev.occurred_at)} · {relativeTime(ev.occurred_at)}
                    </div>
                  </li>
                )
              })}
            </ol>
          )}

          {hasMore && !error && (
            <div className="mt-3 flex justify-center">
              <button
                type="button"
                disabled={eventsQuery.isFetchingNextPage}
                onClick={() => void eventsQuery.fetchNextPage()}
                className="flex items-center gap-1.5 rounded-xl border border-white/10 bg-white/[0.04] px-4 py-1.5 text-[12px] text-slate-300 transition-colors hover:border-cyan-300/30 hover:text-cyan-200 disabled:opacity-50"
              >
                {eventsQuery.isFetchingNextPage ? (
                  <>
                    <RefreshCw size={12} className="animate-spin" /> 加载中…
                  </>
                ) : (
                  <>
                    <Unplug size={12} /> 加载更早的事件
                  </>
                )}
              </button>
            </div>
          )}
        </div>
      </motion.aside>
    </div>
  )
}

function Stat({
  label,
  value,
  sub,
  accent,
  mono,
}: {
  label: string
  value: string
  sub?: string
  accent?: string
  mono?: boolean
}) {
  return (
    <div className="rounded-xl border border-white/8 bg-white/[0.03] px-3 py-2.5">
      <div className="text-[10px] tracking-wider text-slate-500 uppercase">{label}</div>
      <div className={`mt-1 truncate text-[12.5px] font-medium ${mono ? 'font-mono' : ''} ${accent ?? 'text-slate-200'}`}>
        {value}
      </div>
      {sub && <div className="mt-0.5 truncate font-mono text-[10px] text-slate-600">{sub}</div>}
    </div>
  )
}
