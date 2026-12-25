import { useMemo, useState } from 'react'
import {
  Copy,
  FileJson,
  FileSpreadsheet,
  History,
  Pencil,
  Power,
  Search,
  Tag,
} from 'lucide-react'
import type { Device, DeviceType } from '../api/types'
import {
  DEVICE_TYPE_OPTIONS,
  deviceExtras,
  deviceMeta,
  deviceTitle,
  formatDuration,
  formatTime,
  isManualType,
  relativeTime,
  typeHintText,
} from '../lib/deviceMeta'

interface DeviceListViewProps {
  devices: Device[]
  demo: boolean
  empty: boolean
  loadError?: string | null
  loading: boolean
  onRename: (device: Device) => void
  onWake: (device: Device) => void
  onViewHistory: (device: Device) => void
  onCopy: (text: string, label: string) => void
  onSetType: (device: Device, type: DeviceType) => void
  onExport: (format: 'csv' | 'json') => void
}

export function DeviceListView({
  devices,
  demo,
  empty,
  loadError,
  loading,
  onRename,
  onWake,
  onViewHistory,
  onCopy,
  onSetType,
  onExport,
}: DeviceListViewProps) {
  const [query, setQuery] = useState('')
  const [statusFilter, setStatusFilter] = useState<'all' | 'online' | 'offline'>('all')
  const [typeFilter, setTypeFilter] = useState<'all' | DeviceType>('all')

  const typeCounts = useMemo(() => {
    const m = new Map<DeviceType, number>()
    for (const d of devices) m.set(d.type, (m.get(d.type) ?? 0) + 1)
    return m
  }, [devices])

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    return devices
      .filter((d) => (statusFilter === 'all' ? true : statusFilter === 'online' ? d.online : !d.online))
      .filter((d) => (typeFilter === 'all' ? true : d.type === typeFilter))
      .filter((d) =>
        !q
          ? true
          : [d.name, d.hostname, d.ip, d.mac, d.vendor, d.note, d.services?.join(' '), deviceMeta(d.type).label]
              .join(' ')
              .toLowerCase()
              .includes(q),
      )
      .sort(
        (a, b) =>
          Number(b.is_gateway) - Number(a.is_gateway) ||
          a.ip.localeCompare(b.ip, undefined, { numeric: true }),
      )
  }, [devices, statusFilter, typeFilter, query])

  return (
    <div className="glass flex h-full flex-col overflow-hidden rounded-2xl">
      <div className="flex flex-wrap items-center gap-3 border-b border-white/8 px-5 py-4">
        <div>
          <div className="text-[14px] font-semibold text-slate-100">设备台账</div>
          <div className="mt-0.5 text-[11px] text-slate-500">
            共 {devices.length} 台设备 · {devices.filter((d) => d.online).length} 台在线
            {demo ? ' · 演示数据' : ''}
          </div>
        </div>
        <div className="flex-1" />
        <div className="flex rounded-xl border border-white/10 bg-white/[0.03] p-0.5" role="group" aria-label="在线状态筛选">
          {(['all', 'online', 'offline'] as const).map((f) => (
            <button
              key={f}
              type="button"
              onClick={() => setStatusFilter(f)}
              aria-pressed={statusFilter === f}
              className={[
                'rounded-lg px-2.5 py-1 text-[11.5px] transition-colors',
                statusFilter === f ? 'bg-cyan-400/18 text-cyan-100' : 'text-slate-400 hover:text-slate-200',
              ].join(' ')}
            >
              {f === 'all' ? '全部' : f === 'online' ? '在线' : '离线'}
            </button>
          ))}
        </div>
        <div className="relative">
          <Search size={13} className="absolute top-1/2 left-2.5 -translate-y-1/2 text-slate-500" />
          <input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="搜索名称 / IP / MAC / 厂商 / 服务"
            aria-label="搜索设备"
            className="w-[230px] rounded-xl border border-white/10 bg-white/[0.04] py-1.5 pr-3 pl-8 text-[12px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
          />
        </div>
        <div className="flex items-center gap-1">
          <button
            type="button"
            onClick={() => onExport('csv')}
            className="flex items-center gap-1 rounded-lg border border-white/10 bg-white/[0.03] px-2.5 py-1.5 text-[11.5px] text-slate-300 hover:border-cyan-300/30 hover:text-cyan-200"
            title="服务端导出 CSV"
          >
            <FileSpreadsheet size={13} /> CSV
          </button>
          <button
            type="button"
            onClick={() => onExport('json')}
            className="flex items-center gap-1 rounded-lg border border-white/10 bg-white/[0.03] px-2.5 py-1.5 text-[11.5px] text-slate-300 hover:border-cyan-300/30 hover:text-cyan-200"
            title="服务端导出 JSON（含 IP 历史）"
          >
            <FileJson size={13} /> JSON
          </button>
        </div>
      </div>

      {/* Type filter row */}
      <div className="flex flex-wrap items-center gap-1.5 border-b border-white/8 px-5 py-2">
        <span className="mr-1 flex items-center gap-1 text-[10.5px] text-slate-500">
          <Tag size={11} /> 类型
        </span>
        <TypeChip active={typeFilter === 'all'} onClick={() => setTypeFilter('all')} label="全部" />
        {DEVICE_TYPE_OPTIONS.filter((t) => (typeCounts.get(t) ?? 0) > 0 || t === 'unknown').map((t) => (
          <TypeChip
            key={t}
            active={typeFilter === t}
            onClick={() => setTypeFilter(t)}
            label={`${deviceMeta(t).label}${typeCounts.get(t) ? ` ${typeCounts.get(t)}` : ''}`}
          />
        ))}
      </div>

      <div className="flex-1 overflow-auto">
        {loading ? (
          <div className="px-5 py-16 text-center text-[12.5px] text-slate-500">加载设备中…</div>
        ) : filtered.length === 0 ? (
          <div className="flex flex-col items-center gap-2 px-5 py-16 text-slate-500">
            {devices.length === 0 ? (
              <>
                <div className="text-[13px]">{loadError ? '读取设备列表失败' : empty && !demo ? '尚未发现设备' : '暂无设备数据'}</div>
                <div className="text-[11.5px] text-slate-600">
                  {loadError
                    ? loadError
                    : empty && !demo
                      ? '后端设备表为空，可回到拓扑图点击「刷新扫描」或等待首轮扫描完成。'
                      : '无法连接后端，当前不展示伪造数据。'}
                </div>
              </>
            ) : (
              <>
                <div className="text-[13px]">没有匹配的设备</div>
                <div className="text-[11.5px] text-slate-600">调整搜索关键字或筛选条件。</div>
              </>
            )}
          </div>
        ) : (
          <table className="w-full text-left text-[12.5px]">
            <thead className="sticky top-0 z-[1] bg-ink-900/90 text-[10.5px] tracking-wider text-slate-500 uppercase backdrop-blur">
              <tr>
                <th className="px-5 py-2.5 font-medium">设备</th>
                <th className="px-3 py-2.5 font-medium">IP / MAC</th>
                <th className="px-3 py-2.5 font-medium">厂商</th>
                <th className="px-3 py-2.5 font-medium">类型</th>
                <th className="px-3 py-2.5 font-medium">状态</th>
                <th className="px-3 py-2.5 font-medium">在线时长 / 掉线</th>
                <th className="px-3 py-2.5 font-medium">首次 / 最近在线</th>
                <th className="px-5 py-2.5 text-right font-medium">操作</th>
              </tr>
            </thead>
            <tbody>
              {filtered.map((d) => {
                const meta = deviceMeta(d.type)
                const Icon = meta.icon
                const manual = isManualType(d)
                const hint = typeHintText(d)
                const extras = deviceExtras(d)
                const uptime =
                  d.current_uptime_seconds ??
                  (d.online && d.online_since ? Math.max(0, Math.floor(Date.now() / 1000) - d.online_since) : 0)
                return (
                  <tr
                    key={d.id}
                    className="cursor-pointer border-t border-white/5 hover:bg-white/[0.03]"
                    onClick={() => onViewHistory(d)}
                  >
                    <td className="px-5 py-3">
                      <div className="flex items-center gap-2.5">
                        <span
                          className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl border-2"
                          style={{
                            borderColor: d.online ? `${meta.color}88` : '#47556955',
                            background: d.online ? `${meta.color}1f` : '#47556914',
                            boxShadow: d.online ? `0 0 14px -4px ${meta.color}88` : undefined,
                          }}
                          aria-label={`类型：${meta.label}`}
                        >
                          <Icon size={17} strokeWidth={2.1} style={{ color: d.online ? meta.color : '#64748b' }} />
                        </span>
                        <div className="min-w-0">
                          <div className="flex items-center gap-1.5 truncate font-medium text-slate-100">
                            {deviceTitle(d)}
                            {d.is_gateway && (
                              <span className="rounded bg-cyan-400/15 px-1.5 py-px text-[9.5px] text-cyan-200">网关</span>
                            )}
                            {manual && (
                              <span
                                className="rounded bg-cyan-400/15 px-1.5 py-px text-[9.5px] text-cyan-100"
                                title="类型由用户手动指定并固定"
                              >
                                手动指定
                              </span>
                            )}
                          </div>
                          <div className="truncate text-[11px] text-slate-500" title={d.note}>
                            {d.note || d.hostname || '—'}
                            {(d.services?.length ?? 0) > 0 && (
                              <span className="ml-1.5 font-mono text-[10px] text-slate-600">
                                {d.services.slice(0, 3).join(' · ')}
                              </span>
                            )}
                          </div>
                          {(hint || extras.length > 0) && (
                            <div
                              className="mt-0.5 truncate text-[10px] text-slate-500"
                              title={[hint ? `类型依据：${hint}` : '', ...extras].filter(Boolean).join(' · ')}
                            >
                              {hint && <span className="text-slate-400/85">依据：{hint}</span>}
                              {hint && extras.length > 0 && <span className="mx-1 text-slate-600">·</span>}
                              {extras.length > 0 && <span className="text-slate-600">{extras.join(' · ')}</span>}
                            </div>
                          )}
                        </div>
                      </div>
                    </td>
                    <td className="px-3 py-3 font-mono text-[11.5px] text-slate-300">
                      <div>{d.ip || '—'}</div>
                      <div className="text-[10.5px] text-slate-500">{d.mac}</div>
                    </td>
                    <td className="px-3 py-3 text-[12px] text-slate-400">{d.vendor || '—'}</td>
                    <td className="px-3 py-3">
                      <select
                        value={d.type}
                        aria-label="设备类型"
                        onClick={(e) => e.stopPropagation()}
                        onChange={(e) => onSetType(d, e.target.value as DeviceType)}
                        className="rounded-lg border border-white/10 bg-ink-800 px-2 py-1 text-[11px] text-slate-300 outline-none focus:border-cyan-300/40"
                        title={
                          manual
                            ? '已手动指定类型'
                            : d.type_reason
                              ? `自动推断：${d.type_reason}（可修改）`
                              : '自动推断，可修改'
                        }
                      >
                        {DEVICE_TYPE_OPTIONS.map((t) => (
                          <option key={t} value={t}>
                            {deviceMeta(t).label}
                          </option>
                        ))}
                      </select>
                      {manual ? (
                        <div className="mt-1 text-[9.5px] text-cyan-200/80">手动指定</div>
                      ) : (
                        hint && <div className="mt-1 max-w-[140px] truncate text-[9.5px] text-slate-500" title={hint}>{hint}</div>
                      )}
                    </td>
                    <td className="px-3 py-3">
                      <span
                        className={[
                          'inline-flex items-center gap-1.5 rounded-full px-2 py-0.5 text-[10.5px]',
                          d.online ? 'bg-emerald-400/12 text-emerald-300' : 'bg-slate-500/15 text-slate-400',
                        ].join(' ')}
                      >
                        <span className={`h-1.5 w-1.5 rounded-full ${d.online ? 'bg-emerald-400' : 'bg-slate-500'}`} />
                        {d.online ? '在线' : '离线'}
                      </span>
                    </td>
                    <td className="px-3 py-3 text-[11.5px] text-slate-400">
                      <div>{d.online ? formatDuration(uptime) : '—'}</div>
                      <div className="text-[10.5px] text-slate-600">掉线 {d.disconnects ?? 0} 次</div>
                    </td>
                    <td className="px-3 py-3 text-[11.5px] text-slate-400">
                      <div title={formatTime(d.first_seen)}>{relativeTime(d.first_seen)}</div>
                      <div className="text-[10.5px] text-slate-600" title={formatTime(d.last_seen)}>
                        最近 {relativeTime(d.last_seen)}
                      </div>
                    </td>
                    <td className="px-5 py-3">
                      <div className="flex items-center justify-end gap-1" onClick={(e) => e.stopPropagation()}>
                        <IconBtn title="重命名 / 备注 / 类型" onClick={() => onRename(d)}>
                          <Pencil size={13} />
                        </IconBtn>
                        <IconBtn title="Wake-on-LAN" onClick={() => onWake(d)}>
                          <Power size={13} />
                        </IconBtn>
                        <IconBtn title="查看在线历史" onClick={() => onViewHistory(d)}>
                          <History size={13} />
                        </IconBtn>
                        <IconBtn title="复制 IP" onClick={() => onCopy(d.ip, 'IP')}>
                          <Copy size={13} />
                        </IconBtn>
                        <IconBtn title="复制 MAC" onClick={() => onCopy(d.mac, 'MAC')}>
                          <Copy size={13} />
                        </IconBtn>
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
      </div>
    </div>
  )
}

function TypeChip({ active, onClick, label }: { active: boolean; onClick: () => void; label: string }) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-pressed={active}
      className={[
        'rounded-lg px-2 py-0.5 text-[11px] transition-colors',
        active ? 'bg-cyan-400/18 text-cyan-100' : 'bg-white/[0.03] text-slate-400 hover:bg-white/[0.07] hover:text-slate-200',
      ].join(' ')}
    >
      {label}
    </button>
  )
}

function IconBtn({
  title,
  onClick,
  children,
}: {
  title: string
  onClick: () => void
  children: React.ReactNode
}) {
  return (
    <button
      type="button"
      title={title}
      aria-label={title}
      onClick={onClick}
      className="rounded-lg p-1.5 text-slate-500 transition-colors hover:bg-white/8 hover:text-cyan-200"
    >
      {children}
    </button>
  )
}
