import { useMemo, useState } from 'react'
import { Copy, History, Pencil, Power, Search } from 'lucide-react'
import type { Device } from '../api/types'
import { deviceMeta, deviceTitle, relativeTime } from '../lib/deviceMeta'

interface DeviceListViewProps {
  devices: Device[]
  demo: boolean
  onRename: (device: Device) => void
  onWake: (device: Device) => void
  onViewHistory: (device: Device) => void
  onCopy: (text: string, label: string) => void
  onSelect: (device: Device) => void
}

export function DeviceListView({
  devices,
  demo,
  onRename,
  onWake,
  onViewHistory,
  onCopy,
  onSelect,
}: DeviceListViewProps) {
  const [query, setQuery] = useState('')
  const [filter, setFilter] = useState<'all' | 'online' | 'offline'>('all')

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    return devices
      .filter((d) => (filter === 'all' ? true : filter === 'online' ? d.online : !d.online))
      .filter((d) =>
        !q
          ? true
          : [d.name, d.hostname, d.ip, d.mac, d.vendor, d.note, deviceMeta(d.type).label]
              .join(' ')
              .toLowerCase()
              .includes(q),
      )
      .sort((a, b) => Number(b.is_gateway) - Number(a.is_gateway) || a.ip.localeCompare(b.ip, undefined, { numeric: true }))
  }, [devices, filter, query])

  return (
    <div className="glass flex h-full flex-col overflow-hidden rounded-2xl">
      <div className="flex flex-wrap items-center gap-3 border-b border-white/8 px-5 py-4">
        <div>
          <div className="text-[14px] font-semibold text-slate-100">设备列表</div>
          <div className="mt-0.5 text-[11px] text-slate-500">
            共 {devices.length} 台设备 · {devices.filter((d) => d.online).length} 台在线
            {demo ? ' · 演示数据' : ''}
          </div>
        </div>
        <div className="flex-1" />
        <div className="flex rounded-xl border border-white/10 bg-white/[0.03] p-0.5">
          {(['all', 'online', 'offline'] as const).map((f) => (
            <button
              key={f}
              type="button"
              onClick={() => setFilter(f)}
              className={[
                'rounded-lg px-2.5 py-1 text-[11.5px] transition-colors',
                filter === f ? 'bg-cyan-400/18 text-cyan-100' : 'text-slate-400 hover:text-slate-200',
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
            placeholder="搜索名称 / IP / MAC"
            className="w-[190px] rounded-xl border border-white/10 bg-white/[0.04] py-1.5 pr-3 pl-8 text-[12px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
          />
        </div>
      </div>

      <div className="flex-1 overflow-auto">
        {filtered.length === 0 ? (
          <div className="flex flex-col items-center gap-2 px-5 py-16 text-slate-500">
            <div className="text-[13px]">没有匹配的设备</div>
            <div className="text-[11.5px] text-slate-600">调整筛选或等待 Phase 1 发现局域网设备。</div>
          </div>
        ) : (
          <table className="w-full text-left text-[12.5px]">
            <thead className="sticky top-0 bg-ink-900/85 text-[10.5px] tracking-wider text-slate-500 uppercase backdrop-blur">
              <tr>
                <th className="px-5 py-2.5 font-medium">设备</th>
                <th className="px-3 py-2.5 font-medium">IP / MAC</th>
                <th className="px-3 py-2.5 font-medium">厂商</th>
                <th className="px-3 py-2.5 font-medium">状态</th>
                <th className="px-3 py-2.5 font-medium">最近在线</th>
                <th className="px-5 py-2.5 text-right font-medium">操作</th>
              </tr>
            </thead>
            <tbody>
              {filtered.map((d) => {
                const meta = deviceMeta(d.type)
                const Icon = meta.icon
                return (
                  <tr
                    key={d.id}
                    className="cursor-pointer border-t border-white/5 hover:bg-white/[0.03]"
                    onClick={() => onSelect(d)}
                  >
                    <td className="px-5 py-3">
                      <div className="flex items-center gap-2.5">
                        <span
                          className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border"
                          style={{
                            borderColor: `${d.online ? meta.color : '#475569'}55`,
                            background: `${d.online ? meta.color : '#475569'}14`,
                          }}
                        >
                          <Icon size={15} style={{ color: d.online ? meta.color : '#64748b' }} />
                        </span>
                        <div className="min-w-0">
                          <div className="flex items-center gap-1.5 truncate font-medium text-slate-100">
                            {deviceTitle(d)}
                            {d.is_gateway && (
                              <span className="rounded bg-cyan-400/15 px-1.5 py-px text-[9.5px] text-cyan-200">网关</span>
                            )}
                          </div>
                          <div className="truncate text-[11px] text-slate-500">
                            {d.note || d.hostname || meta.label}
                          </div>
                        </div>
                      </div>
                    </td>
                    <td className="px-3 py-3 font-mono text-[11.5px] text-slate-300">
                      <div>{d.ip || '—'}</div>
                      <div className="text-[10.5px] text-slate-500">{d.mac}</div>
                    </td>
                    <td className="px-3 py-3 text-[12px] text-slate-400">{d.vendor || '—'}</td>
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
                    <td className="px-3 py-3 text-[11.5px] text-slate-400">{relativeTime(d.last_seen)}</td>
                    <td className="px-5 py-3">
                      <div className="flex items-center justify-end gap-1" onClick={(e) => e.stopPropagation()}>
                        <IconBtn title="重命名 / 备注" onClick={() => onRename(d)}>
                          <Pencil size={13} />
                        </IconBtn>
                        <IconBtn title="Wake-on-LAN（占位）" onClick={() => onWake(d)}>
                          <Power size={13} />
                        </IconBtn>
                        <IconBtn title="查看历史" onClick={() => onViewHistory(d)}>
                          <History size={13} />
                        </IconBtn>
                        <IconBtn title="复制 IP" onClick={() => onCopy(d.ip, 'IP')}>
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

function IconBtn({ title, onClick, children }: { title: string; onClick: () => void; children: React.ReactNode }) {
  return (
    <button
      type="button"
      title={title}
      onClick={onClick}
      className="rounded-lg p-1.5 text-slate-500 transition-colors hover:bg-white/8 hover:text-cyan-200"
    >
      {children}
    </button>
  )
}
