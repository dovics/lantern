import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import {
  Copy,
  FileJson,
  FileSpreadsheet,
  Globe,
  History,
  Info,
  Link2,
  Pencil,
  Power,
  Search,
  Tag,
  Waypoints,
  WifiOff,
  X,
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
  isTailnet,
  osIcon,
  osLabel,
  relativeTime,
  TAILNET_COLOR,
  typeHintText,
} from '../lib/deviceMeta'
import { linkAutoLabel, linksFeatureAvailable, mergedTailnetIds } from '../lib/deviceLinks'
import { useDeviceLinkActions } from '../hooks/useDeviceLinkActions'
import { useDeviceLinksQuery } from '../hooks/queries'
import { buildLinkMenuItems } from './DeviceLinkMenu'
import { ContextMenu } from './ContextMenu'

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
  const [netFilter, setNetFilter] = useState<'all' | 'lan' | 'tailnet'>('all')
  // Classification info popover (opened from the ⓘ next to the type select).
  const [infoDevice, setInfoDevice] = useState<Device | null>(null)
  const [infoPos, setInfoPos] = useState<{ x: number; y: number } | null>(null)
  const infoTimer = useRef<number | undefined>(undefined)

  const cancelInfoClose = useCallback(() => {
    if (infoTimer.current !== undefined) {
      window.clearTimeout(infoTimer.current)
      infoTimer.current = undefined
    }
  }, [])
  const openInfo = useCallback(
    (d: Device, el: HTMLElement) => {
      cancelInfoClose()
      const r = el.getBoundingClientRect()
      setInfoDevice(d)
      setInfoPos({ x: r.left, y: r.bottom + 6 })
    },
    [cancelInfoClose],
  )
  const closeInfo = useCallback(() => {
    cancelInfoClose()
    setInfoDevice(null)
    setInfoPos(null)
  }, [cancelInfoClose])
  const scheduleInfoClose = useCallback(() => {
    cancelInfoClose()
    infoTimer.current = window.setTimeout(() => {
      setInfoDevice(null)
      setInfoPos(null)
    }, 180)
  }, [cancelInfoClose])

  // Close the popover on Escape or a click elsewhere.
  useEffect(() => {
    if (!infoDevice) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') closeInfo()
    }
    const onDown = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (t?.closest('[data-testid="device-type-info-popover"]')) return
      if (t?.closest('[data-testid="device-type-info"]')) return
      closeInfo()
    }
    window.addEventListener('keydown', onKey)
    window.addEventListener('mousedown', onDown)
    return () => {
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('mousedown', onDown)
    }
  }, [infoDevice, closeInfo])

  const lanCount = useMemo(() => devices.filter((d) => !isTailnet(d)).length, [devices])
  const tailnetCount = useMemo(() => devices.filter((d) => isTailnet(d)).length, [devices])
  // --- LAN ↔ Tailscale links (optional backend feature) ---
  const linksQuery = useDeviceLinksQuery()
  const linksAvailable = linksFeatureAvailable(devices, Boolean(linksQuery.isSuccess))
  const linkActions = useDeviceLinkActions()
  const [linkMenu, setLinkMenu] = useState<{ point: { x: number; y: number }; device: Device } | null>(null)
  const mergedIds = useMemo(() => mergedTailnetIds(devices), [devices])
  const mergedByLan = useMemo(() => {
    const m = new Map<number, Device>()
    for (const t of devices) {
      if (!isTailnet(t) || !mergedIds.has(t.id)) continue
      const lanId = t.link?.linked_device_id
      if (lanId != null) m.set(lanId, t)
    }
    return m
  }, [devices, mergedIds])
  const openLinkMenu = useCallback((e: React.MouseEvent, d: Device) => {
    e.preventDefault()
    e.stopPropagation()
    setLinkMenu({ point: { x: e.clientX, y: e.clientY }, device: d })
  }, [])
  // Opens the link menu anchored to a clicked button (used by the row action
  // icon, where the click coordinates would be far from the device row).
  const openLinkMenuAt = useCallback(
    (key: string, x: number, y: number, d: Device) => {
      setLinkMenu({ point: { x, y }, device: d })
      void key
    },
    [],
  )

  // LAN devices whose hostname also appears on a tailnet node (same physical
  // machine discovered twice — shown side by side, never merged).
  const lanHostnames = useMemo(() => {
    const m = new Map<string, string>()
    for (const d of devices) {
      if (isTailnet(d)) continue
      const h = (d.hostname || '').trim().toLowerCase()
      if (h && h.length >= 3) m.set(h, deviceTitle(d))
    }
    return m
  }, [devices])

  const typeCounts = useMemo(() => {
    const m = new Map<DeviceType, number>()
    for (const d of devices) {
      if (mergedIds.has(d.id)) continue
      m.set(d.type, (m.get(d.type) ?? 0) + 1)
    }
    return m
  }, [devices, mergedIds])

  /**
   * Rows shown in the list: linked LAN + tailnet pairs collapse into one row
   * (keyed by the LAN primary record, with `merged` = the tailnet record).
   * Unlinked tailnet records stay as standalone rows. Filtering / searching
   * matches either half of a merged row.
   */
  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    const matches = (d: Device, merged: Device | undefined): boolean => {
      const online = d.online || (merged?.online ?? false)
      if (statusFilter === 'online' && !online) return false
      if (statusFilter === 'offline' && online) return false
      if (typeFilter !== 'all' && d.type !== typeFilter && merged?.type !== typeFilter) return false
      if (netFilter === 'lan' && isTailnet(d)) return false
      if (netFilter === 'tailnet' && !isTailnet(d) && !merged) return false
      if (!q) return true
      const parts = [d, ...(merged ? [merged] : [])]
      return parts
        .map((p) =>
          [
            p.name,
            p.hostname,
            p.ip,
            p.mac,
            p.vendor,
            p.note,
            p.os,
            p.model,
            p.tailnet_dns_name,
            p.tailnet_id,
            p.services?.join(' '),
            deviceMeta(p.type).label,
          ].join(' '),
        )
        .join(' ')
        .toLowerCase()
        .includes(q)
    }
    const rows: { device: Device; merged?: Device }[] = []
    for (const d of devices) {
      if (isTailnet(d)) {
        // Linked tailnet records are merged into their LAN primary row;
        // unmerged ones stay as standalone Tailscale rows.
        if (mergedIds.has(d.id)) continue
        if (netFilter === 'lan') continue
        if (matches(d, undefined)) rows.push({ device: d })
        continue
      }
      const merged = mergedByLan.get(d.id)
      if (netFilter === 'tailnet' && !merged) continue
      if (matches(d, merged)) rows.push({ device: d, merged })
    }
    return rows.sort(
      (a, b) =>
        Number(isTailnet(a.device)) - Number(isTailnet(b.device)) ||
        Number(b.device.is_gateway) - Number(a.device.is_gateway) ||
        a.device.ip.localeCompare(b.device.ip, undefined, { numeric: true }),
    )
  }, [devices, mergedIds, mergedByLan, statusFilter, typeFilter, netFilter, query])

  const mergedPairCount = mergedIds.size
  const displayDeviceCount = devices.length - mergedPairCount

  return (
    <div className="glass flex h-full flex-col overflow-hidden rounded-2xl">
      <div className="flex flex-wrap items-center gap-2 border-b border-white/8 px-3 py-3 sm:gap-3 sm:px-5 sm:py-4">
        <div>
          <div className="text-[14px] font-semibold text-slate-100">设备台账</div>
          <div className="mt-0.5 text-[11px] text-slate-500">
            共 {displayDeviceCount} 台设备 · {devices.filter((d) => d.online).length} 台在线
            {tailnetCount > 0 ? ` · 局域网 ${lanCount} · Tailscale ${tailnetCount}` : ''}
            {mergedPairCount > 0 ? ` · 已合并 ${mergedPairCount} 对` : ''}
            {demo ? ' · 演示数据' : ''}
          </div>
        </div>
        <div className="hidden flex-1 sm:block" />
        {tailnetCount > 0 && (
          <div className="flex max-w-full overflow-x-auto rounded-xl border border-white/10 bg-white/[0.03] p-0.5 no-scrollbar" role="group" aria-label="网络筛选">
            {(
              [
                { k: 'all', label: '全部网络' },
                { k: 'lan', label: `局域网 ${lanCount}` },
                { k: 'tailnet', label: `Tailscale ${tailnetCount}` },
              ] as const
            ).map((f) => (
              <button
                key={f.k}
                type="button"
                onClick={() => setNetFilter(f.k)}
                aria-pressed={netFilter === f.k}
                className={[
                  'flex shrink-0 items-center gap-1 rounded-lg px-2.5 py-1.5 text-[11.5px] transition-colors sm:py-1',
                  netFilter === f.k
                    ? f.k === 'tailnet'
                      ? 'bg-teal-400/18 text-teal-100'
                      : 'bg-cyan-400/18 text-cyan-100'
                    : 'text-slate-400 hover:text-slate-200',
                ].join(' ')}
              >
                {f.k === 'lan' && <Globe size={11} />}
                {f.k === 'tailnet' && <Waypoints size={11} />}
                {f.label}
              </button>
            ))}
          </div>
        )}
        <div className="flex shrink-0 rounded-xl border border-white/10 bg-white/[0.03] p-0.5" role="group" aria-label="在线状态筛选">
          {(['all', 'online', 'offline'] as const).map((f) => (
            <button
              key={f}
              type="button"
              onClick={() => setStatusFilter(f)}
              aria-pressed={statusFilter === f}
              className={[
                'rounded-lg px-2.5 py-1.5 text-[11.5px] transition-colors sm:py-1',
                statusFilter === f ? 'bg-cyan-400/18 text-cyan-100' : 'text-slate-400 hover:text-slate-200',
              ].join(' ')}
            >
              {f === 'all' ? '全部' : f === 'online' ? '在线' : '离线'}
            </button>
          ))}
        </div>
        <div className="relative w-full sm:w-auto">
          <Search size={13} className="absolute top-1/2 left-2.5 -translate-y-1/2 text-slate-500" />
          <input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="搜索名称 / IP / MAC / 厂商 / 服务"
            aria-label="搜索设备"
            className="w-full rounded-xl border border-white/10 bg-white/[0.04] py-2 pr-3 pl-8 text-[12px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40 sm:w-[230px] sm:py-1.5"
          />
        </div>
        <div className="flex items-center gap-1">
          <button
            type="button"
            onClick={() => onExport('csv')}
            className="flex min-h-9 items-center gap-1 rounded-lg border border-white/10 bg-white/[0.03] px-2.5 py-1.5 text-[11.5px] text-slate-300 hover:border-cyan-300/30 hover:text-cyan-200 sm:min-h-0"
            title="服务端导出 CSV"
          >
            <FileSpreadsheet size={13} /> CSV
          </button>
          <button
            type="button"
            onClick={() => onExport('json')}
            className="flex min-h-9 items-center gap-1 rounded-lg border border-white/10 bg-white/[0.03] px-2.5 py-1.5 text-[11.5px] text-slate-300 hover:border-cyan-300/30 hover:text-cyan-200 sm:min-h-0"
            title="服务端导出 JSON（含 IP 历史）"
          >
            <FileJson size={13} /> JSON
          </button>
        </div>
      </div>

      {/* Type filter row */}
      <div className="touch-scroll no-scrollbar flex items-center gap-1.5 overflow-x-auto border-b border-white/8 px-3 py-2 sm:flex-wrap sm:overflow-visible sm:px-5">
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
          <>
            {/* Phone card list (<md): every action is tappable, no hover needed */}
            <div className="flex flex-col gap-2 p-2 md:hidden" data-testid="device-card-list">
              {filtered.map(({ device: d, merged }) => (
                <DeviceCard
                  key={d.id}
                  d={d}
                  merged={merged}
                  tailnet={isTailnet(d)}
                  lanHostnames={lanHostnames}
                  linksAvailable={linksAvailable}
                  infoOpen={infoDevice?.id === d.id}
                  onRename={() => onRename(d)}
                  onWake={() => onWake(d)}
                  onViewHistory={() => onViewHistory(d)}
                  onViewMerged={merged ? () => onViewHistory(merged) : undefined}
                  onCopy={onCopy}
                  onSetType={(t) => onSetType(d, t)}
                  onLinkMenu={(e) => openLinkMenu(e, d)}
                  onInfoToggle={(el) => {
                    if (infoDevice?.id === d.id) closeInfo()
                    else openInfo(d, el)
                  }}
                />
              ))}
            </div>

            <div className="hidden md:block">
          <table className="w-full table-fixed text-left text-[12.5px]" data-testid="device-table">
            <thead className="sticky top-0 z-[1] bg-ink-900/90 text-[10.5px] tracking-wider text-slate-500 uppercase backdrop-blur">
              <tr>
                <th className="px-4 py-2.5 font-medium xl:px-5">设备</th>
                <th className="w-[150px] px-2.5 py-2.5 font-medium xl:w-[164px]">IP / MAC</th>
                <th className="hidden w-[100px] px-2.5 py-2.5 font-medium xl:table-cell">厂商</th>
                <th className="w-[116px] px-2.5 py-2.5 font-medium">类型</th>
                <th className="w-[72px] px-2.5 py-2.5 font-medium">状态</th>
                <th className="w-[96px] px-2.5 py-2.5 font-medium">在线时长 / 掉线</th>
                <th className="hidden w-[100px] px-2.5 py-2.5 font-medium xl:table-cell">最近在线</th>
                <th className="w-[140px] px-4 py-2.5 text-right font-medium xl:w-[154px] xl:px-5">操作</th>
              </tr>
            </thead>
            <tbody>
              {filtered.map(({ device: d, merged }) => {
                const meta = deviceMeta(d.type)
                const Icon = meta.icon
                const manual = isManualType(d)
                const tailnet = isTailnet(d)
                const osName = osLabel(d.os)
                const OsIcon = osIcon(d.os)
                const hint = typeHintText(d)
                const extras = deviceExtras(d)
                const mergedOs = merged ? osLabel(merged.os) : ''
                const mergedOnline = merged ? merged.online : false
                const linkLabel = d.link ? linkAutoLabel(d.link.source) : merged?.link ? linkAutoLabel(merged.link.source) : ''
                const dupLanTitle = tailnet && !d.name && d.hostname ? lanHostnames.get(d.hostname.trim().toLowerCase()) : undefined
                const uptime =
                  d.current_uptime_seconds ??
                  (d.online && d.online_since ? Math.max(0, Math.floor(Date.now() / 1000) - d.online_since) : 0)
                return (
                  <tr
                    key={d.id}
                    className={[
                      'cursor-pointer border-t border-white/5 hover:bg-white/[0.03]',
                      tailnet ? 'bg-teal-400/[0.025] hover:bg-teal-400/[0.055]' : '',
                    ].join(' ')}
                    data-network={tailnet ? 'tailnet' : 'lan'}
                    data-device-id={d.id}
                    data-merged-tailnet-id={merged ? merged.id : undefined}
                    onClick={() => onViewHistory(d)}
                    onContextMenu={(e) => {
                      if (linksAvailable) openLinkMenu(e, d)
                    }}
                  >
                    <td className="px-4 py-3 xl:px-5">
                      <div className="flex min-w-0 items-center gap-2.5">
                        <span className="relative shrink-0">
                          <span
                            className="flex h-9 w-9 items-center justify-center rounded-xl border-2"
                            style={{
                              borderColor: d.online ? `${meta.color}88` : '#47556955',
                              background: d.online ? `${meta.color}1f` : '#47556914',
                              boxShadow: d.online ? `0 0 14px -4px ${meta.color}88` : undefined,
                            }}
                            aria-label={`类型：${meta.label}`}
                          >
                            <Icon size={17} strokeWidth={2.1} style={{ color: d.online ? meta.color : '#64748b' }} />
                          </span>
                          {tailnet && (
                            <span
                              className="absolute -top-1.5 -right-1.5 flex h-4 w-4 items-center justify-center rounded-full border border-teal-300/60 bg-ink-900 text-teal-200"
                              title={`Tailscale${osName ? ` · ${osName}` : ''}`}
                            >
                              <OsIcon size={9} strokeWidth={2.2} />
                            </span>
                          )}
                          {merged && (
                            <span
                              className="absolute -top-1.5 -right-1.5 flex h-4 w-4 items-center justify-center rounded-full border border-teal-300/60 bg-ink-900 text-teal-200"
                              title={`已关联 Tailscale${mergedOs ? ` · ${mergedOs}` : ''}${merged.ip ? ` · ${merged.ip}` : ''}`}
                              data-testid="row-merged-tailscale-badge"
                            >
                              <Waypoints size={9} strokeWidth={2.2} />
                            </span>
                          )}
                        </span>
                        <div className="min-w-0 flex-1">
                          <div className="flex min-w-0 items-center gap-1.5 font-medium text-slate-100">
                            <span className="truncate" title={deviceTitle(d)}>{deviceTitle(d)}</span>
                            {d.is_gateway && (
                              <span className="rounded bg-cyan-400/15 px-1.5 py-px text-[9.5px] text-cyan-200">网关</span>
                            )}
                            {tailnet && (
                              <span
                                className="inline-flex items-center gap-0.5 rounded bg-teal-400/15 px-1.5 py-px text-[9.5px] font-semibold text-teal-200"
                                title={`Tailscale tailnet 节点${osName ? ` · ${osName}` : ''}${d.tailnet_dns_name ? ` · ${d.tailnet_dns_name}` : ''}`}
                              >
                                <Waypoints size={9} /> Tailscale
                              </span>
                            )}
                            {merged && (
                              <span
                                className="inline-flex items-center gap-0.5 rounded bg-teal-400/15 px-1.5 py-px text-[9.5px] font-semibold text-teal-200"
                                style={{ boxShadow: `inset 0 0 0 1px ${TAILNET_COLOR}40` }}
                                title={`已关联 Tailscale 节点${mergedOs ? ` · ${mergedOs}` : ''}${merged.tailnet_dns_name ? ` · ${merged.tailnet_dns_name}` : ''}${linkLabel ? ` · ${linkLabel}` : ''}`}
                                data-testid="row-merged-tailscale-tag"
                              >
                                <Waypoints size={9} /> Tailscale
                              </span>
                            )}
                            {d.link_blocked && !d.link && tailnet && (
                              <span
                                className="rounded bg-slate-500/20 px-1.5 py-px text-[9.5px] text-slate-300"
                                title="已手动解除自动关联；可在右键菜单中恢复自动关联"
                                data-testid="row-link-blocked-tag"
                              >
                                已解除关联
                              </span>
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
                          <div className="truncate text-[11px] text-slate-500" title={d.note || d.hostname}>
                            {tailnet ? (
                              <>
                                {[osName, d.exit_node ? 'Exit Node' : '', d.hostname].filter(Boolean).join(' · ') || '—'}
                                {d.tags && d.tags.length > 0 && (
                                  <span className="ml-1.5 font-mono text-[10px] text-teal-300/70">{d.tags.join(' ')}</span>
                                )}
                              </>
                            ) : (
                              <>
                                {d.note || d.hostname || '—'}
                                {(d.services?.length ?? 0) > 0 && (
                                  <span className="ml-1.5 font-mono text-[10px] text-slate-600">
                                    {d.services.slice(0, 3).join(' · ')}
                                  </span>
                                )}
                              </>
                            )}
                          </div>
                          {dupLanTitle && (
                            <div
                              className="mt-0.5 truncate text-[10px] text-teal-300/65"
                              title={`同名主机也出现在局域网设备中（${dupLanTitle}）；同一物理机在 LAN 与 tailnet 各有一条记录，不自动合并`}
                            >
                              也可能对应局域网设备 {dupLanTitle}
                            </div>
                          )}
                          {merged && (
                            <div
                              className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[10px] text-teal-200/80"
                              title={`已关联 Tailscale 节点 ${deviceTitle(merged)} · ${merged.ip}${mergedOs ? ` · ${mergedOs}` : ''}${linkLabel ? ` · ${linkLabel}` : ''}`}
                              data-testid="row-merged-tailnet-line"
                            >
                              <Link2 size={10} className="shrink-0 text-teal-300/80" />
                              <span className="truncate font-mono">{merged.ip || '—'}</span>
                              <span className="shrink-0 text-teal-100/70">{deviceTitle(merged)}</span>
                              {mergedOs && <span className="shrink-0 text-slate-500">{mergedOs}</span>}
                              <span
                                className={[
                                  'shrink-0 rounded px-1 py-px text-[9px]',
                                  mergedOnline ? 'bg-emerald-400/12 text-emerald-300' : 'bg-slate-500/15 text-slate-400',
                                ].join(' ')}
                              >
                                {mergedOnline ? '在线' : '离线'}
                              </span>
                            </div>
                          )}
                        </div>
                      </div>
                    </td>
                    <td className="px-2.5 py-3 font-mono text-[11.5px] text-slate-300">
                      <div className="truncate" title={d.ip}>{d.ip || '—'}</div>
                      {merged ? (
                        <div className="truncate text-[10.5px] text-teal-300/75" title={`Tailscale ${merged.ip}`}>
                          {merged.ip || '—'}
                        </div>
                      ) : null}
                      {d.mac ? (
                        <div className="truncate text-[10.5px] text-slate-500" title={d.mac}>{d.mac}</div>
                      ) : !merged && tailnet ? (
                        <div className="truncate text-[10.5px] text-teal-300/60" title={d.tailnet_dns_name || d.tailnet_id}>
                          {d.tailnet_dns_name || 'Tailscale（无 MAC）'}
                        </div>
                      ) : !merged ? (
                        <div className="text-[10.5px] text-slate-600">—</div>
                      ) : null}
                    </td>
                    <td className="hidden px-2.5 py-3 text-[12px] text-slate-400 xl:table-cell">
                      {merged ? (
                        <span
                          className="inline-flex max-w-full items-center gap-1"
                          title={`局域网厂商 ${d.vendor || '—'} · Tailscale 系统 ${mergedOs || '—'}`}
                        >
                          <span className="truncate text-slate-400">{d.vendor || '—'}</span>
                          {mergedOs && (
                            <span className="inline-flex shrink-0 items-center gap-0.5 text-teal-200/80">
                              <OsIcon size={11} className="text-teal-300/80" />
                              {mergedOs}
                            </span>
                          )}
                        </span>
                      ) : tailnet ? (
                        <span className="inline-flex max-w-full items-center gap-1 text-teal-200/80">
                          <OsIcon size={12} className="shrink-0 text-teal-300/80" />
                          <span className="truncate" title={osName || 'Tailscale'}>{osName || 'Tailscale'}</span>
                        </span>
                      ) : (
                        <span className="block truncate" title={d.vendor || undefined}>{d.vendor || '—'}</span>
                      )}
                    </td>
                    <td className="px-2.5 py-3">
                      <div className="flex items-center gap-0.5">
                        <select
                          value={d.type}
                          aria-label="设备类型"
                          onClick={(e) => e.stopPropagation()}
                          onChange={(e) => onSetType(d, e.target.value as DeviceType)}
                          className="min-w-0 flex-1 rounded-lg border border-white/10 bg-ink-800 px-1 py-1 text-[10.5px] text-slate-300 outline-none focus:border-cyan-300/40"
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
                        {(hint || extras.length > 0 || d.type_reason) && (
                          <button
                            type="button"
                            aria-label={`查看 ${deviceTitle(d)} 的类型依据`}
                            aria-expanded={infoDevice?.id === d.id}
                            data-testid="device-type-info"
                            onClick={(e) => {
                              e.stopPropagation()
                              if (infoDevice?.id === d.id) closeInfo()
                              else openInfo(d, e.currentTarget)
                            }}
                            onMouseEnter={(e) => openInfo(d, e.currentTarget)}
                            onMouseLeave={scheduleInfoClose}
                            onFocus={(e) => openInfo(d, e.currentTarget)}
                            onBlur={scheduleInfoClose}
                            className={[
                              'shrink-0 rounded-md p-1 transition-colors hover:bg-cyan-400/15 hover:text-cyan-200 focus:outline-none focus-visible:ring-2 focus-visible:ring-cyan-300/60',
                              manual ? 'text-cyan-300/80' : 'text-slate-500',
                            ].join(' ')}
                            title={manual ? '手动指定' : hint ? `类型依据：${hint}` : '查看类型依据'}
                          >
                            <Info size={12} />
                          </button>
                        )}
                      </div>
                      {manual && (
                        <div className="mt-1 truncate text-[9.5px] text-cyan-200/80">手动指定</div>
                      )}
                    </td>
                    <td className="px-2.5 py-3">
                      <span
                        className={[
                          'inline-flex items-center gap-1.5 whitespace-nowrap rounded-full px-2 py-0.5 text-[10.5px]',
                          d.online ? 'bg-emerald-400/12 text-emerald-300' : 'bg-slate-500/15 text-slate-400',
                        ].join(' ')}
                      >
                        <span className={`h-1.5 w-1.5 rounded-full ${d.online ? 'bg-emerald-400' : 'bg-slate-500'}`} />
                        {d.online ? '在线' : '离线'}
                      </span>
                    </td>
                    <td className="px-2.5 py-3 text-[11.5px] text-slate-400">
                      <div className="truncate" title={d.online ? formatDuration(uptime) : undefined}>{d.online ? formatDuration(uptime) : '—'}</div>
                      <div className="truncate text-[10.5px] text-slate-600">掉线 {d.disconnects ?? 0} 次</div>
                    </td>
                    <td className="hidden px-2.5 py-3 text-[11.5px] text-slate-400 xl:table-cell">
                      <div className="truncate" title={`首次 ${formatTime(d.first_seen)}`}>{relativeTime(d.first_seen)}</div>
                      <div className="truncate text-[10.5px] text-slate-600" title={`最近 ${formatTime(d.last_seen)}`}>
                        最近 {relativeTime(d.last_seen)}
                      </div>
                    </td>
                    <td className="px-4 py-3 xl:px-5">
                      <div className="flex items-center justify-end gap-1" onClick={(e) => e.stopPropagation()}>
                        <IconBtn title="重命名 / 备注 / 类型" onClick={() => onRename(d)}>
                          <Pencil size={13} />
                        </IconBtn>
                        <IconBtn
                          title={tailnet ? 'Wake-on-LAN 仅支持局域网设备（Tailscale 节点不支持）' : 'Wake-on-LAN'}
                          disabled={tailnet}
                          onClick={() => onWake(d)}
                        >
                          {tailnet ? <WifiOff size={13} /> : <Power size={13} />}
                        </IconBtn>
                        <IconBtn title="查看在线历史" onClick={() => onViewHistory(d)}>
                          <History size={13} />
                        </IconBtn>
                        <IconBtn title="复制 IP" onClick={() => onCopy(d.ip, 'IP')}>
                          <Copy size={13} />
                        </IconBtn>
                        <IconBtn
                          title={d.mac ? '复制 MAC' : 'Tailscale 节点没有 MAC 地址'}
                          disabled={!d.mac}
                          onClick={() => onCopy(d.mac, 'MAC')}
                        >
                          <Copy size={13} />
                        </IconBtn>
                        {linksAvailable && (merged || tailnet || d.link) && (
                          <IconBtn
                            title={merged || d.link ? '管理 Tailscale 关联（解除 / 改关联）' : '关联到局域网设备'}
                            onClick={(e) => {
                              const r = (e.currentTarget as HTMLElement).getBoundingClientRect()
                              openLinkMenuAt('row', r.left, r.bottom + 4, d)
                            }}
                          >
                            <Link2 size={13} />
                          </IconBtn>
                        )}
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
            </div>
          </>
        )}
      </div>

      {/* Classification info popover */}
      {infoDevice && infoPos && (
        <TypeInfoPopover
          device={infoDevice}
          pos={infoPos}
          onClose={closeInfo}
          onMouseEnter={cancelInfoClose}
          onMouseLeave={scheduleInfoClose}
        />
      )}

      {/* LAN ↔ Tailscale link menu (right-click row / link button) */}
      <ContextMenu
        point={linkMenu?.point ?? null}
        title={linkMenu ? `${deviceTitle(linkMenu.device)} · 设备关联` : undefined}
        items={
          linkMenu
            ? buildLinkMenuItems(linkMenu.device, devices, linksAvailable, {
                onViewDevice: (dev) => onViewHistory(dev),
                onUnlink: (lan, tail) => void linkActions.unlink(lan, tail),
                onLinkTailnet: (tail, lan) => void linkActions.link(lan, tail),
                onRestoreAuto: (tail) => void linkActions.restoreAuto(tail),
              })
            : []
        }
        onClose={() => setLinkMenu(null)}
      />
    </div>
  )
}

/** Phone-sized device card: icon, title, badges, IP/MAC, type select and tap actions. */
function DeviceCard({
  d,
  merged,
  tailnet,
  lanHostnames,
  linksAvailable,
  infoOpen,
  onRename,
  onWake,
  onViewHistory,
  onViewMerged,
  onCopy,
  onSetType,
  onLinkMenu,
  onInfoToggle,
}: {
  d: Device
  merged?: Device
  tailnet: boolean
  lanHostnames: Map<string, string>
  linksAvailable: boolean
  infoOpen: boolean
  onRename: () => void
  onWake: () => void
  onViewHistory: () => void
  onViewMerged?: () => void
  onCopy: (text: string, label: string) => void
  onSetType: (type: DeviceType) => void
  onLinkMenu: (e: React.MouseEvent) => void
  onInfoToggle: (el: HTMLElement) => void
}) {
  const meta = deviceMeta(d.type)
  const Icon = meta.icon
  const manual = isManualType(d)
  const osName = osLabel(d.os)
  const OsIcon = osIcon(d.os)
  const hint = typeHintText(d)
  const extras = deviceExtras(d)
  const mergedOs = merged ? osLabel(merged.os) : ''
  const mergedOnline = merged ? merged.online : false
  const linkLabel = d.link ? linkAutoLabel(d.link.source) : merged?.link ? linkAutoLabel(merged.link.source) : ''
  const showLinkAction = linksAvailable && (Boolean(merged) || Boolean(d.link) || tailnet)
  const dupLanTitle = tailnet && !d.name && d.hostname ? lanHostnames.get(d.hostname.trim().toLowerCase()) : undefined
  const uptime =
    d.current_uptime_seconds ??
    (d.online && d.online_since ? Math.max(0, Math.floor(Date.now() / 1000) - d.online_since) : 0)
  const hasInfo = Boolean(hint || extras.length > 0 || d.type_reason)
  const btn =
    'flex h-10 min-w-10 flex-1 items-center justify-center gap-1 rounded-xl border border-white/8 bg-white/[0.03] px-2 text-[11.5px] text-slate-300 active:bg-white/[0.08] disabled:opacity-35'
  return (
    <div
      className={[
        'rounded-xl border p-3',
        merged
          ? 'border-teal-300/20 bg-teal-400/[0.03]'
          : tailnet
            ? 'border-teal-300/15 bg-teal-400/[0.03]'
            : 'border-white/8 bg-white/[0.025]',
      ].join(' ')}
      data-device-id={d.id}
      data-network={tailnet ? 'tailnet' : 'lan'}
      data-merged-tailnet-id={merged ? merged.id : undefined}
      data-testid="device-card"
      onContextMenu={(e) => {
        if (linksAvailable) onLinkMenu(e)
      }}
    >
      {/* Header row: tap opens history */}
      <div className="flex cursor-pointer items-start gap-2.5" onClick={onViewHistory}>
        <span className="relative shrink-0">
          <span
            className="flex h-10 w-10 items-center justify-center rounded-xl border-2"
            style={{
              borderColor: d.online ? `${meta.color}88` : '#47556955',
              background: d.online ? `${meta.color}1f` : '#47556914',
              boxShadow: d.online ? `0 0 14px -4px ${meta.color}88` : undefined,
            }}
            aria-label={`类型：${meta.label}`}
          >
            <Icon size={18} strokeWidth={2.1} style={{ color: d.online ? meta.color : '#64748b' }} />
          </span>
          {tailnet && (
            <span
              className="absolute -top-1.5 -right-1.5 flex h-4 w-4 items-center justify-center rounded-full border border-teal-300/60 bg-ink-900 text-teal-200"
              title={`Tailscale${osName ? ` · ${osName}` : ''}`}
            >
              <OsIcon size={9} strokeWidth={2.2} />
            </span>
          )}
          {merged && (
            <span
              className="absolute -top-1.5 -right-1.5 flex h-4 w-4 items-center justify-center rounded-full border border-teal-300/60 bg-ink-900 text-teal-200"
              title={`已关联 Tailscale${mergedOs ? ` · ${mergedOs}` : ''}${merged.ip ? ` · ${merged.ip}` : ''}`}
            >
              <Waypoints size={9} strokeWidth={2.2} />
            </span>
          )}
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-1.5 font-medium text-slate-100">
            <span className="truncate text-[13.5px]" title={deviceTitle(d)}>{deviceTitle(d)}</span>
            {d.is_gateway && (
              <span className="rounded bg-cyan-400/15 px-1.5 py-px text-[9.5px] text-cyan-200">网关</span>
            )}
            {tailnet && (
              <span className="inline-flex items-center gap-0.5 rounded bg-teal-400/15 px-1.5 py-px text-[9.5px] font-semibold text-teal-200">
                <Waypoints size={9} /> Tailscale
              </span>
            )}
            {merged && (
              <span
                className="inline-flex items-center gap-0.5 rounded bg-teal-400/15 px-1.5 py-px text-[9.5px] font-semibold text-teal-200"
                style={{ boxShadow: `inset 0 0 0 1px ${TAILNET_COLOR}40` }}
                title={`已关联 Tailscale 节点${mergedOs ? ` · ${mergedOs}` : ''}${merged.tailnet_dns_name ? ` · ${merged.tailnet_dns_name}` : ''}${linkLabel ? ` · ${linkLabel}` : ''}`}
              >
                <Waypoints size={9} /> Tailscale
              </span>
            )}
            {d.link_blocked && !d.link && tailnet && (
              <span className="rounded bg-slate-500/20 px-1.5 py-px text-[9.5px] text-slate-300" title="已手动解除自动关联">
                已解除关联
              </span>
            )}
            {manual && <span className="rounded bg-cyan-400/15 px-1.5 py-px text-[9.5px] text-cyan-100">手动指定</span>}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-[11.5px] text-slate-300">
            <span>{d.ip || '—'}</span>
            {merged && <span className="text-teal-200/85">{merged.ip || '—'}</span>}
            {d.mac ? (
              <span className="text-[10.5px] text-slate-500">{d.mac}</span>
            ) : !merged && tailnet ? (
              <span className="truncate text-[10.5px] text-teal-300/60">{d.tailnet_dns_name || 'Tailscale（无 MAC）'}</span>
            ) : null}
            <span
              className={[
                'inline-flex items-center gap-1 rounded-full px-1.5 py-px font-sans text-[10px]',
                d.online ? 'bg-emerald-400/12 text-emerald-300' : 'bg-slate-500/15 text-slate-400',
              ].join(' ')}
            >
              <span className={`h-1.5 w-1.5 rounded-full ${d.online ? 'bg-emerald-400' : 'bg-slate-500'}`} />
              {d.online ? '在线' : '离线'}
            </span>
          </div>
          <div className="mt-1 truncate text-[11px] text-slate-500">
            {tailnet
              ? [osName, d.exit_node ? 'Exit Node' : '', d.hostname].filter(Boolean).join(' · ') || '—'
              : d.note || d.hostname || '—'}
            {(d.services?.length ?? 0) > 0 && (
              <span className="ml-1.5 font-mono text-[10px] text-slate-600">{d.services.slice(0, 3).join(' · ')}</span>
            )}
          </div>
          <div className="mt-0.5 text-[10.5px] text-slate-500">
            {d.online ? `在线 ${formatDuration(uptime)}` : `最近在线 ${relativeTime(d.last_seen)}`} · 掉线 {d.disconnects ?? 0} 次
            {d.vendor && !tailnet ? ` · ${d.vendor}` : ''}
          </div>
          {dupLanTitle && (
            <div className="mt-0.5 truncate text-[10px] text-teal-300/65">也可能对应局域网设备 {dupLanTitle}</div>
          )}
          {merged && (
            <div
              className="mt-1 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[10px] text-teal-200/80"
              data-testid="card-merged-tailnet-line"
            >
              <Link2 size={10} className="shrink-0 text-teal-300/80" />
              <span className="font-mono">{merged.ip || '—'}</span>
              <span className="truncate text-teal-100/70">{deviceTitle(merged)}</span>
              {mergedOs && <span className="text-slate-500">{mergedOs}</span>}
              <span
                className={[
                  'rounded px-1 py-px text-[9px]',
                  mergedOnline ? 'bg-emerald-400/12 text-emerald-300' : 'bg-slate-500/15 text-slate-400',
                ].join(' ')}
              >
                {mergedOnline ? '在线' : '离线'}
              </span>
              {onViewMerged && (
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation()
                    onViewMerged()
                  }}
                  className="ml-auto rounded-lg border border-teal-300/25 bg-teal-400/10 px-2 py-1 text-[10px] text-teal-100 active:bg-teal-400/20"
                >
                  查看 Tailscale 记录
                </button>
              )}
            </div>
          )}
        </div>
      </div>

      {/* Type select + info */}
      <div className="mt-2.5 flex items-center gap-1.5" onClick={(e) => e.stopPropagation()}>
        <select
          value={d.type}
          aria-label="设备类型"
          onChange={(e) => onSetType(e.target.value as DeviceType)}
          className="h-10 min-w-0 flex-1 rounded-xl border border-white/10 bg-ink-800 px-2.5 text-[12px] text-slate-300 outline-none focus:border-cyan-300/40"
          title={manual ? '已手动指定类型' : d.type_reason ? `自动推断：${d.type_reason}` : '自动推断，可修改'}
        >
          {DEVICE_TYPE_OPTIONS.map((t) => (
            <option key={t} value={t}>
              {deviceMeta(t).label}
            </option>
          ))}
        </select>
        {hasInfo && (
          <button
            type="button"
            aria-label={`查看 ${deviceTitle(d)} 的类型依据`}
            aria-expanded={infoOpen}
            data-testid="device-type-info"
            onClick={(e) => onInfoToggle(e.currentTarget)}
            className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border border-white/10 bg-white/[0.03] text-slate-400 active:bg-white/[0.08]"
          >
            <Info size={15} />
          </button>
        )}
      </div>

      {/* Actions: always visible, 40px targets */}
      <div className="mt-2 flex items-center gap-1.5" onClick={(e) => e.stopPropagation()}>
        <button type="button" className={btn} onClick={onRename} aria-label="重命名 / 备注 / 类型">
          <Pencil size={13} /> 重命名
        </button>
        <button
          type="button"
          className={btn}
          disabled={tailnet}
          onClick={onWake}
          aria-label="Wake-on-LAN"
          title={tailnet ? 'Wake-on-LAN 仅支持局域网设备' : 'Wake-on-LAN'}
        >
          {tailnet ? <WifiOff size={13} /> : <Power size={13} />} WOL
        </button>
        <button type="button" className={btn} onClick={() => onCopy(d.ip, 'IP')} aria-label="复制 IP">
          <Copy size={13} /> IP
        </button>
        <button
          type="button"
          className={btn}
          disabled={!d.mac}
          onClick={() => onCopy(d.mac, 'MAC')}
          aria-label="复制 MAC"
        >
          <Copy size={13} /> MAC
        </button>
      </div>
      {showLinkAction && (
        <button
          type="button"
          onClick={onLinkMenu}
          data-testid="card-link-action"
          className="mt-1.5 flex h-10 w-full items-center justify-center gap-1.5 rounded-xl border border-teal-300/20 bg-teal-400/[0.06] text-[11.5px] text-teal-100 active:bg-teal-400/15"
        >
          <Link2 size={13} />
          {merged || d.link ? '管理 Tailscale 关联（解除 / 改关联）' : '关联到局域网设备 / 恢复自动关联'}
        </button>
      )}
    </div>
  )
}

function TypeInfoPopover({
  device: d,
  pos,
  onClose,
  onMouseEnter,
  onMouseLeave,
}: {
  device: Device
  pos: { x: number; y: number }
  onClose: () => void
  onMouseEnter: () => void
  onMouseLeave: () => void
}) {
  const hint = typeHintText(d)
  const extras = deviceExtras(d)
  // Clamp inside the viewport.
  const width = 320
  const left = Math.max(8, Math.min(pos.x, window.innerWidth - width - 8))
  const top = Math.max(8, Math.min(pos.y, window.innerHeight - 190))
  return createPortal(
    <div
      className="fixed z-[1100] w-[320px] max-w-[calc(100vw-16px)]"
      style={{ left, top }}
      onMouseEnter={onMouseEnter}
      onMouseLeave={onMouseLeave}
      onClick={(e) => e.stopPropagation()}
      data-testid="device-type-info-popover"
      role="tooltip"
    >
      <div className="glass-strong rounded-xl p-3 text-[11px] leading-relaxed text-slate-300 shadow-[0_20px_60px_-20px_rgba(0,0,0,0.9)]">
        <div className="mb-1.5 flex items-center justify-between gap-2">
          <span className="min-w-0 truncate text-[12px] font-medium text-slate-100">{deviceTitle(d)}</span>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭类型依据"
            className="rounded p-0.5 text-slate-500 hover:bg-white/10 hover:text-slate-200"
          >
            <X size={12} />
          </button>
        </div>
        <div className="mb-1 flex flex-wrap items-center gap-1.5">
          <span className="rounded bg-cyan-400/15 px-1.5 py-px text-[10px] text-cyan-200">
            {deviceMeta(d.type).label}
          </span>
          {d.type_source === 'manual' ? (
            <span className="rounded bg-cyan-400/15 px-1.5 py-px text-[10px] text-cyan-100">手动指定</span>
          ) : d.type_confidence != null && d.type_confidence > 0 && d.type_confidence < 1 ? (
            <span className="rounded bg-white/5 px-1.5 py-px font-mono text-[10px] text-slate-400">
              置信度 {Math.round(d.type_confidence * 100)}%
            </span>
          ) : null}
          {isTailnet(d) && (
            <span className="inline-flex items-center gap-0.5 rounded bg-teal-400/15 px-1.5 py-px text-[10px] text-teal-200">
              <Waypoints size={9} /> Tailscale{osLabel(d.os) ? ` · ${osLabel(d.os)}` : ''}
            </span>
          )}
        </div>
        {d.type_source === 'manual' ? (
          <div className="text-slate-400">类型由用户手动指定并固定；自动识别不会覆盖。</div>
        ) : d.type_reason ? (
          <div>
            <span className="text-slate-500">识别依据：</span>
            <span className="text-slate-200">{d.type_reason}</span>
          </div>
        ) : hint ? (
          <div>
            <span className="text-slate-500">识别提示：</span>
            <span className="text-slate-200">{hint}</span>
          </div>
        ) : (
          <div className="text-slate-500">暂无识别依据。</div>
        )}
        {extras.length > 0 && (
          <div className="mt-1.5 flex flex-wrap gap-x-3 gap-y-0.5 text-slate-400">
            {extras.map((x) => (
              <span key={x}>{x}</span>
            ))}
          </div>
        )}
        <div className="mt-1.5 border-t border-white/5 pt-1.5 text-[10px] text-slate-500">
          可在左侧「类型」下拉中手动修改并固定。
        </div>
      </div>
    </div>,
    document.body,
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
  disabled,
  children,
}: {
  title: string
  onClick: (e: React.MouseEvent<HTMLButtonElement>) => void
  disabled?: boolean
  children: React.ReactNode
}) {
  return (
    <button
      type="button"
      title={title}
      aria-label={title}
      disabled={disabled}
      onClick={onClick}
      className="rounded-lg p-1.5 text-slate-500 transition-colors hover:bg-white/8 hover:text-cyan-200 disabled:cursor-not-allowed disabled:opacity-35 disabled:hover:bg-transparent disabled:hover:text-slate-500"
    >
      {children}
    </button>
  )
}
