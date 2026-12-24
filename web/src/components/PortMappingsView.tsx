import { useMemo, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Plus, Search, Trash2 } from 'lucide-react'
import { createPortMapping, deletePortMapping } from '../api/client'
import type { Device, PortMapping } from '../api/types'
import { usePortMappingsQuery } from '../hooks/queries'
import { deviceTitle } from '../lib/deviceMeta'
import { queryKeys } from '../hooks/queries'

interface PortMappingsViewProps {
  devices: Device[]
  demo: boolean
  prefillDevice: Device | null
  onToast: (message: string, kind?: 'info' | 'success' | 'warn') => void
}

export function PortMappingsView({ devices, demo, prefillDevice, onToast }: PortMappingsViewProps) {
  const { data, isError, isLoading } = usePortMappingsQuery()
  const queryClient = useQueryClient()
  const mappings = data?.mappings ?? []

  const [protocol, setProtocol] = useState<'TCP' | 'UDP'>('TCP')
  const [externalPort, setExternalPort] = useState('')
  const [internalPort, setInternalPort] = useState('')
  const [internalIP, setInternalIP] = useState(prefillDevice?.ip ?? '')
  const [name, setName] = useState(prefillDevice ? `${deviceTitle(prefillDevice)} 映射` : '')
  const [deviceId, setDeviceId] = useState<number | ''>(prefillDevice?.id ?? '')

  const [query, setQuery] = useState('')
  const [formOpen, setFormOpen] = useState(Boolean(prefillDevice))

  const create = useMutation({
    mutationFn: () =>
      createPortMapping({
        device_id: deviceId === '' ? undefined : deviceId,
        name: name.trim() || 'lantern',
        protocol,
        external_port: Number(externalPort),
        internal_port: Number(internalPort),
        internal_ip: internalIP.trim(),
      }),
    onSuccess: (m) => {
      onToast(`已保存映射 ${m.protocol} ${m.external_port} → ${m.internal_ip}:${m.internal_port}（占位，Phase 1 下发到路由器）`, 'success')
      void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
      setExternalPort('')
      setInternalPort('')
    },
    onError: (err: Error) => onToast(`保存失败：${err.message}`, 'warn'),
  })

  const remove = useMutation({
    mutationFn: (id: number) => deletePortMapping(id),
    onSuccess: () => {
      onToast('映射已删除', 'success')
      void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
    },
    onError: (err: Error) => onToast(`删除失败：${err.message}`, 'warn'),
  })

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return mappings
    return mappings.filter((m) =>
      [m.name, m.internal_ip, String(m.external_port), String(m.internal_port), m.protocol]
        .join(' ')
        .toLowerCase()
        .includes(q),
    )
  }, [mappings, query])

  const canSubmit = internalIP.trim() !== '' && Number(externalPort) > 0 && Number(internalPort) > 0 && !create.isPending

  return (
    <div className="glass flex h-full flex-col overflow-hidden rounded-2xl">
      <div className="flex flex-wrap items-center gap-3 border-b border-white/8 px-5 py-4">
        <div>
          <div className="text-[14px] font-semibold text-slate-100">UPnP 端口映射</div>
          <div className="mt-0.5 text-[11px] text-slate-500">
            骨架阶段仅写入本地台账；枚举 / 下发 / 保活将在 Phase 1 接入 UPnP IGD。
          </div>
        </div>
        <div className="flex-1" />
        <div className="relative">
          <Search size={13} className="absolute top-1/2 left-2.5 -translate-y-1/2 text-slate-500" />
          <input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="搜索端口 / IP / 名称"
            className="w-[190px] rounded-xl border border-white/10 bg-white/[0.04] py-1.5 pr-3 pl-8 text-[12px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
          />
        </div>
        <button
          type="button"
          onClick={() => setFormOpen((v) => !v)}
          className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-3.5 py-2 text-[12px] font-semibold text-slate-950 hover:opacity-90"
        >
          <Plus size={14} />
          新建映射
        </button>
      </div>

      {formOpen && (
        <form
          className="grid grid-cols-2 gap-3 border-b border-white/8 bg-white/[0.02] px-5 py-4 md:grid-cols-12"
          onSubmit={(e) => {
            e.preventDefault()
            if (canSubmit) create.mutate()
          }}
        >
          <Field label="协议" className="md:col-span-2">
            <select
              value={protocol}
              onChange={(e) => setProtocol(e.target.value as 'TCP' | 'UDP')}
              className="w-full rounded-xl border border-white/10 bg-ink-800 px-2.5 py-2 text-[12.5px] text-slate-200 outline-none focus:border-cyan-300/40"
            >
              <option value="TCP">TCP</option>
              <option value="UDP">UDP</option>
            </select>
          </Field>
          <Field label="外部端口" className="md:col-span-2">
            <input
              value={externalPort}
              onChange={(e) => setExternalPort(e.target.value.replace(/\D/g, '').slice(0, 5))}
              inputMode="numeric"
              placeholder="8080"
              className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-2 font-mono text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
            />
          </Field>
          <Field label="内部端口" className="md:col-span-2">
            <input
              value={internalPort}
              onChange={(e) => setInternalPort(e.target.value.replace(/\D/g, '').slice(0, 5))}
              inputMode="numeric"
              placeholder="80"
              className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-2 font-mono text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
            />
          </Field>
          <Field label="内部 IP" className="md:col-span-3">
            <input
              value={internalIP}
              onChange={(e) => setInternalIP(e.target.value)}
              placeholder="192.168.1.59"
              className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-2 font-mono text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
            />
          </Field>
          <Field label="关联设备 / 描述" className="md:col-span-3">
            <div className="flex gap-2">
              <select
                value={deviceId}
                onChange={(e) => {
                  const v = e.target.value === '' ? '' : Number(e.target.value)
                  setDeviceId(v)
                  const d = devices.find((x) => x.id === v)
                  if (d?.ip) setInternalIP(d.ip)
                }}
                className="min-w-0 flex-1 rounded-xl border border-white/10 bg-ink-800 px-2.5 py-2 text-[12.5px] text-slate-200 outline-none focus:border-cyan-300/40"
              >
                <option value="">不关联</option>
                {devices.map((d) => (
                  <option key={d.id} value={d.id}>
                    {deviceTitle(d)}
                  </option>
                ))}
              </select>
              <input
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="描述"
                className="min-w-0 flex-1 rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-2 text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
              />
            </div>
          </Field>
          <div className="col-span-2 flex items-end justify-end md:col-span-12">
            <button
              type="submit"
              disabled={!canSubmit}
              className="rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 disabled:cursor-not-allowed disabled:opacity-40"
            >
              {create.isPending ? '保存中…' : '保存映射（占位）'}
            </button>
          </div>
        </form>
      )}

      <div className="flex-1 overflow-auto">
        {isLoading && <div className="px-5 py-8 text-[12.5px] text-slate-500">加载中…</div>}
        {isError && (
          <div className="px-5 py-8 text-[12.5px] text-slate-500">
            后端不可达，无法读取端口映射{demo ? '（当前为演示模式）' : ''}。
          </div>
        )}
        {!isLoading && !isError && filtered.length === 0 && (
          <div className="flex flex-col items-center gap-2 px-5 py-16 text-slate-500">
            <div className="text-[13px]">暂无端口映射</div>
            <div className="text-[11.5px] text-slate-600">
              点击「新建映射」登记一条，或等待 Phase 1 从路由器枚举现有映射。
            </div>
          </div>
        )}
        {!isLoading && !isError && filtered.length > 0 && (
          <table className="w-full text-left text-[12.5px]">
            <thead className="sticky top-0 bg-ink-900/85 text-[10.5px] tracking-wider text-slate-500 uppercase backdrop-blur">
              <tr>
                <th className="px-5 py-2.5 font-medium">协议</th>
                <th className="px-3 py-2.5 font-medium">公网端口</th>
                <th className="px-3 py-2.5 font-medium">内网目标</th>
                <th className="px-3 py-2.5 font-medium">描述</th>
                <th className="px-3 py-2.5 font-medium">来源</th>
                <th className="px-5 py-2.5 text-right font-medium">操作</th>
              </tr>
            </thead>
            <tbody>
              {filtered.map((m: PortMapping) => (
                <tr key={m.id} className="border-t border-white/5 hover:bg-white/[0.03]">
                  <td className="px-5 py-3">
                    <span
                      className={[
                        'rounded-md px-1.5 py-0.5 font-mono text-[10.5px] font-semibold',
                        m.protocol === 'TCP' ? 'bg-sky-400/15 text-sky-300' : 'bg-violet-400/15 text-violet-300',
                      ].join(' ')}
                    >
                      {m.protocol}
                    </span>
                  </td>
                  <td className="px-3 py-3 font-mono text-slate-200">{m.external_port}</td>
                  <td className="px-3 py-3 font-mono text-slate-300">
                    {m.internal_ip}:{m.internal_port}
                  </td>
                  <td className="px-3 py-3 text-slate-300">
                    {m.name}
                    {m.device_id ? (
                      <span className="ml-2 text-[10.5px] text-slate-500">
                        {(() => {
                          const d = devices.find((x) => x.id === m.device_id)
                          return d ? deviceTitle(d) : ''
                        })()}
                      </span>
                    ) : null}
                  </td>
                  <td className="px-3 py-3 text-[11px] text-slate-500">
                    {m.source === 'upnp' ? 'UPnP' : '手动'}
                  </td>
                  <td className="px-5 py-3 text-right">
                    <button
                      type="button"
                      onClick={() => remove.mutate(m.id)}
                      disabled={remove.isPending}
                      className="rounded-lg p-1.5 text-slate-500 transition-colors hover:bg-rose-500/15 hover:text-rose-300"
                      title="删除映射"
                    >
                      <Trash2 size={14} />
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  )
}

function Field({ label, className, children }: { label: string; className?: string; children: React.ReactNode }) {
  return (
    <label className={`block ${className ?? ''}`}>
      <span className="mb-1 block text-[10.5px] text-slate-500">{label}</span>
      {children}
    </label>
  )
}
