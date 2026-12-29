import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import {
  Copy,
  FileJson,
  FileSpreadsheet,
  GitMerge,
  Globe,
  History,
  Info,
  Layers,
  Link2,
  Pencil,
  Power,
  Search,
  Split,
  Tag,
  Terminal,
  Waypoints,
  WifiOff,
  X,
} from 'lucide-react'
import type { Device, DeviceType } from '../api/types'
import {
  canWake,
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
import { linkAutoLabel, linksFeatureAvailable } from '../lib/deviceLinks'
import {
  buildDeviceGroups,
  groupIsSelf,
  memberTitle,
  mergeAutoLabel,
  mergeConfidenceLabel,
  mergesFeatureAvailable,
  type DeviceGroup,
  type GroupMember,
} from '../lib/deviceGroups'
import { SelfBadge } from './SelfBadge'
import { useDeviceLinkActions } from '../hooks/useDeviceLinkActions'
import { useDeviceMergeActions } from '../hooks/useDeviceMergeActions'
import { useDeviceLinksQuery, useDeviceMergesQuery } from '../hooks/queries'
import { buildLinkMenuItems } from './DeviceLinkMenu'
import { buildMergeMenuItems } from './DeviceMergeMenu'
import { ContextMenu, type MenuItem } from './ContextMenu'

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
  onSsh?: (device: Device) => void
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
  onSsh,
}: DeviceListViewProps) {
  const [query, setQuery] = useState('')
  const [statusFilter, setStatusFilter] = useState<'all' | 'online' | 'offline'>('all')
  const [typeFilter, setTypeFilter] = useState<'all' | DeviceType>('all')
  const [netFilter, setNetFilter] = useState<'all' | 'lan' | 'tailnet'>('all')
  // Classification info popover (opened from the ⓘ next to the type select).
  const [infoDevice, setInfoDevice] = useState<Device | null>(null)
  const [infoPos, setInfoPos] = useState<{ x: number; y: number } | null>(null)
  const infoTimer = useRef<number | undefined>(undefined)
  // Expanded merge-group member rows (keyed by group key).
  const [expanded, setExpanded] = useState<Record<string, boolean>>({})
  // Merge members popover (opened from the "×N" badge).
  const [membersOpen, setMembersOpen] = useState<string | null>(null)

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

  // Close the members popover on Escape or outside click.
  useEffect(() => {
    if (!membersOpen) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setMembersOpen(null)
    }
    const onDown = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (t?.closest('[data-testid="merge-members-popover"]')) return
      if (t?.closest('[data-testid="merge-members-badge"]')) return
      setMembersOpen(null)
    }
    window.addEventListener('keydown', onKey)
    window.addEventListener('mousedown', onDown)
    return () => {
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('mousedown', onDown)
    }
  }, [membersOpen])

  // --- LAN ↔ Tailscale links + random-MAC duplicate merges (optional backend features) ---
  const linksQuery = useDeviceLinksQuery()
  const mergesQuery = useDeviceMergesQuery()
  const linksAvailable = linksFeatureAvailable(devices, Boolean(linksQuery.isSuccess))
  const mergesAvailable = mergesFeatureAvailable(devices, Boolean(mergesQuery.isSuccess))
  const linkActions = useDeviceLinkActions()
  const mergeActions = useDeviceMergeActions()

  const groups = useMemo(
    () => buildDeviceGroups(devices, mergesQuery.data?.merges ?? []),
    [devices, mergesQuery.data],
  )
  const [rowMenu, setRowMenu] = useState<{ point: { x: number; y: number }; device: Device; group: DeviceGroup | null } | null>(null)

  const openRowMenu = useCallback((point: { x: number; y: number }, d: Device, g: DeviceGroup | null) => {
    setRowMenu({ point, device: d, group: g })
  }, [])
  const openRowMenuAtEvent = useCallback(
    (e: React.MouseEvent, d: Device, g: DeviceGroup | null) => {
      e.preventDefault()
      e.stopPropagation()
      openRowMenu({ x: e.clientX, y: e.clientY }, d, g)
    },
    [openRowMenu],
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

  const lanGroups = useMemo(() => groups.filter((g) => !g.isTailnetOnly), [groups])
  const lanCount = lanGroups.reduce((n, g) => n + g.lanIds.length, 0)
  const tailnetCount = useMemo(() => {
    let n = 0
    for (const g of groups) n += g.isTailnetOnly ? 1 : g.tailnets.length
    return n
  }, [groups])
  const mergedPairCount = useMemo(() => groups.reduce((n, g) => n + g.tailnets.length, 0), [groups])
  const mergedMemberCount = useMemo(() => lanGroups.reduce((n, g) => n + g.members.length, 0), [lanGroups])
  const groupOnlineCount = useMemo(() => groups.filter((g) => g.anyOnline).length, [groups])
  const displayDeviceCount = groups.length

  const typeCounts = useMemo(() => {
    const m = new Map<DeviceType, number>()
    for (const g of groups) {
      const t = g.device.type
      m.set(t, (m.get(t) ?? 0) + 1)
    }
    return m
  }, [groups])

  /**
   * Rows shown in the list: one row per merge group (primary LAN device + its
   * merged random-MAC members + any linked tailnet record). Tailnet-only
   * records stay as standalone rows. Filtering / searching matches every
   * underlying device in the group.
   */
  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    const matches = (g: DeviceGroup): boolean => {
      if (statusFilter === 'online' && !g.anyOnline) return false
      if (statusFilter === 'offline' && g.anyOnline) return false
      if (typeFilter !== 'all' && !g.allDevices.some((d) => d.type === typeFilter)) return false
      if (netFilter === 'lan' && g.isTailnetOnly) return false
      if (netFilter === 'tailnet' && !g.isTailnetOnly && g.tailnets.length === 0) return false
      if (!q) return true
      const parts: Device[] = [...g.allDevices]
      // Include embedded member summaries (may lack a full device record).
      for (const m of g.members) {
        parts.push({
          id: m.id,
          name: m.name,
          hostname: m.hostname,
          ip: m.ip,
          mac: m.mac,
          vendor: m.vendor ?? '',
          type: m.type,
          model: m.model,
          os: m.os,
          services: m.services ?? [],
        } as Device)
      }
      for (const t of g.tailnets) {
        if (!parts.some((p) => p.id === t.id)) parts.push(t)
      }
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
    return groups
      .filter((g) => {
        if (netFilter === 'lan' && g.isTailnetOnly) return false
        if (netFilter === 'tailnet' && !g.isTailnetOnly && g.tailnets.length === 0) return false
        return matches(g)
      })
      .sort(
        (a, b) =>
          Number(a.isTailnetOnly) - Number(b.isTailnetOnly) ||
          // 本机 group always sorts first (matches backend `is_self DESC`).
          Number(!groupIsSelf(a)) - Number(!groupIsSelf(b)) ||
          Number(Boolean(b.device.is_gateway)) - Number(Boolean(a.device.is_gateway)) ||
          a.displayIp.localeCompare(b.displayIp, undefined, { numeric: true }),
      )
  }, [groups, statusFilter, typeFilter, netFilter, query])

  const linkMenuItemsFor = useCallback(
    (device: Device, group: DeviceGroup | null): MenuItem[] => {
      const items: MenuItem[] = []
      if (onSsh && group?.device) {
        items.push({
          id: 'ssh-open',
          label: 'SSH 终端 / 文件',
          icon: Terminal,
          onSelect: () => onSsh(group.device),
        })
      }
      if (linksAvailable) {
        // A group's tailnet link may sit on a merged member record; build the
        // link menu against the LAN record that actually carries the link.
        // (buildLinkMenuItems itself suppresses unlink/relink for 本机 pairs.)
        const linkDevice = group?.link && group.linkLan ? group.linkLan : device
        items.push(
          ...buildLinkMenuItems(linkDevice, devices, linksAvailable, {
            onViewDevice: (dev) => onViewHistory(dev),
            onUnlink: (lan, tail) => void linkActions.unlink(lan, tail),
            onLinkTailnet: (tail, lan) => void linkActions.link(lan, tail),
            onRestoreAuto: (tail) => void linkActions.restoreAuto(tail),
          }),
        )
      }
      if (mergesAvailable && group && !groupIsSelf(group)) {
        const mergeItems = buildMergeMenuItems(group, groups, mergesAvailable, {
          onViewDevice: (dev) => onViewHistory(dev),
          onUnlinkMerge: (primary, memberId, memberLabel) => {
            const member =
              devices.find((d) => d.id === memberId) ??
              ({ id: memberId, ip: '', mac: '', hostname: memberLabel } as Device)
            void mergeActions.unlink(primary, member)
          },
          onLinkMerge: (primary, secondary) => void mergeActions.link(primary, secondary),
          onRestoreAuto: (dev) => void mergeActions.restoreAuto(dev),
          onRestoreAutoPair: (primaryId, mergedId) => void mergeActions.restoreAutoPair(primaryId, mergedId),
        })
        items.push(...mergeItems.map((it, i) => (items.length > 0 && i === 0 ? { ...it, separatorBefore: true } : it)))
      }
      return items
    },
    [devices, groups, linksAvailable, mergesAvailable, linkActions, mergeActions, onViewHistory, onSsh],
  )
  // Computed once per open row menu so an empty menu (e.g. 本机 with no merge
  // entries on an old backend) never renders an empty popup.
  const rowMenuItems = useMemo(
    () => (rowMenu ? linkMenuItemsFor(rowMenu.device, rowMenu.group) : []),
    [rowMenu, linkMenuItemsFor],
  )

  return (
    <div className="glass flex h-full flex-col overflow-hidden rounded-2xl">
      <div className="flex flex-wrap items-center gap-2 border-b border-white/8 px-3 py-3 sm:gap-3 sm:px-5 sm:py-4">
        <div>
          <div className="text-[14px] font-semibold text-slate-100">设备台账</div>
          <div className="mt-0.5 text-[11px] text-slate-500">
            共 {displayDeviceCount} 台设备 · {groupOnlineCount} 台在线
            {tailnetCount > 0 ? ` · 局域网 ${lanCount} · Tailscale ${tailnetCount}` : ''}
            {mergedPairCount > 0 ? ` · 已合并 ${mergedPairCount} 对` : ''}
            {mergedMemberCount > 0 ? ` · 已合并 ${mergedMemberCount} 个随机 MAC` : ''}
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
              {filtered.map((g) => (
                <DeviceCard
                  key={g.key}
                  g={g}
                  lanHostnames={lanHostnames}
                  linksAvailable={linksAvailable}
                  mergesAvailable={mergesAvailable}
                  infoOpen={infoDevice?.id === g.device.id}
                  expanded={Boolean(expanded[g.key])}
                  onToggleExpand={() => setExpanded((prev) => ({ ...prev, [g.key]: !prev[g.key] }))}
                  onRename={() => onRename(g.device)}
                  onWake={() => onWake(g.device)}
                  onViewHistory={() => onViewHistory(g.device)}
                  onViewMerged={g.tailnet ? () => onViewHistory(g.tailnet as Device) : undefined}
                  onViewMember={(m) => onViewHistory(m.device ?? ({ id: m.id, ip: m.ip, mac: m.mac, hostname: m.hostname, name: m.name } as Device))}
                  onSplitMember={(m) => {
                    const member = devices.find((x) => x.id === m.id) ?? ({ id: m.id, ip: m.ip, mac: m.mac, hostname: m.hostname } as Device)
                    void mergeActions.unlink(g.device, member)
                  }}
                  onCopy={onCopy}
                  onSetType={(t) => onSetType(g.device, t)}
                  onSsh={onSsh ? () => onSsh(g.device) : undefined}
                  onMenu={(e) => openRowMenuAtEvent(e, g.device, g)}
                  onInfoToggle={(el) => {
                    if (infoDevice?.id === g.device.id) closeInfo()
                    else openInfo(g.device, el)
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
                  {filtered.map((g) => {
                    const d = g.device
                    const tailnet = isTailnet(d)
                    const merged = g.tailnet
                    const hasMembers = g.members.length > 0
                    const meta = deviceMeta(d.type)
                    const Icon = meta.icon
                    const manual = isManualType(d)
                    const online = tailnet ? d.online : g.online
                    const osName = osLabel(d.os)
                    const OsIcon = osIcon(d.os)
                    const hint = typeHintText(d)
                    const extras = deviceExtras(d)
                    const mergedOs = merged ? osLabel(merged.os) : ''
                    const mergedOnline = merged ? merged.online : false
                    const linkLabel = g.link ? linkAutoLabel(g.link.source) : merged?.link ? linkAutoLabel(merged.link.source) : ''
                    const dupLanTitle = tailnet && !d.name && d.hostname ? lanHostnames.get(d.hostname.trim().toLowerCase()) : undefined
                    const uptime =
                      d.current_uptime_seconds ??
                      (d.online && d.online_since ? Math.max(0, Math.floor(Date.now() / 1000) - d.online_since) : 0)
                    const isExpanded = Boolean(expanded[g.key])
                    const memberIps = g.ips.slice(1)
                    const mergeReason = g.mergeReason || g.members.find((m) => m.merge_reason)?.merge_reason
                    // 本机: dual-network group (LAN 192.168.1.59 + Tailscale 100.64.0.101).
                    const selfGroup = groupIsSelf(g)
                    const wolAllowed = canWake(d) && !selfGroup
                    const wolTitle = selfGroup
                      ? '本机设备不支持 Wake-on-LAN'
                      : tailnet
                        ? 'Wake-on-LAN 仅支持局域网设备（Tailscale 节点不支持）'
                        : 'Wake-on-LAN'
                    return (
                      <FragmentRow key={g.key}>
                        <tr
                          className={[
                            'cursor-pointer border-t border-white/5 hover:bg-white/[0.03]',
                            tailnet ? 'bg-teal-400/[0.025] hover:bg-teal-400/[0.055]' : '',
                            hasMembers ? 'bg-sky-400/[0.02]' : '',
                          ].join(' ')}
                          data-network={tailnet ? 'tailnet' : 'lan'}
                          data-device-id={d.id}
                          data-is-self={selfGroup ? 'true' : undefined}
                          data-merged-tailnet-id={merged ? merged.id : undefined}
                          data-merged-count={hasMembers ? g.members.length : undefined}
                          data-merged-member-ids={hasMembers ? g.members.map((m) => m.id).join(',') : undefined}
                          onClick={() => onViewHistory(d)}
                          onContextMenu={(e) => {
                            if (linksAvailable || mergesAvailable) openRowMenuAtEvent(e, d, g)
                          }}
                        >
                          <td className="px-4 py-3 xl:px-5">
                            <div className="flex min-w-0 items-center gap-2.5">
                              <span className="relative shrink-0">
                                <span
                                  className="flex h-9 w-9 items-center justify-center rounded-xl border-2"
                                  style={{
                                    borderColor: online ? `${meta.color}88` : '#47556955',
                                    background: online ? `${meta.color}1f` : '#47556914',
                                    boxShadow: online ? `0 0 14px -4px ${meta.color}88` : undefined,
                                  }}
                                  aria-label={`类型：${meta.label}`}
                                >
                                  <Icon size={17} strokeWidth={2.1} style={{ color: online ? meta.color : '#64748b' }} />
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
                                {hasMembers && (
                                  <span
                                    className="absolute -bottom-1.5 -left-1.5 flex h-4 min-w-4 items-center justify-center rounded-full border border-sky-300/60 bg-ink-900 px-0.5 font-mono text-[8.5px] text-sky-200"
                                    title={`已合并 ${g.members.length} 个随机 MAC 记录`}
                                    data-testid="row-merged-members-badge"
                                  >
                                    +{g.members.length}
                                  </span>
                                )}
                              </span>
                              <div className="min-w-0 flex-1">
                                <div className="flex min-w-0 items-center gap-1.5 font-medium text-slate-100">
                                  <span className="truncate" title={deviceTitle(d)}>{deviceTitle(d)}</span>
                                  {d.is_gateway && (
                                    <span className="rounded bg-cyan-400/15 px-1.5 py-px text-[9.5px] text-cyan-200">网关</span>
                                  )}
                                  {selfGroup && <SelfBadge />}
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
                                  {hasMembers && (
                                    <button
                                      type="button"
                                      data-testid="merge-members-badge"
                                      aria-expanded={membersOpen === g.key}
                                      onClick={(e) => {
                                        e.stopPropagation()
                                        setMembersOpen((prev) => (prev === g.key ? null : g.key))
                                      }}
                                      title={`已合并 ${g.members.length} 个随机 MAC 成员（点击查看成员）`}
                                      className="inline-flex shrink-0 items-center gap-0.5 rounded bg-sky-400/15 px-1.5 py-px text-[9.5px] font-semibold text-sky-200 hover:bg-sky-400/25"
                                    >
                                      <Layers size={9} /> ×{g.members.length + 1}
                                      {g.members.some((m) => m.isRandomMac) ? ' · 随机 MAC' : ''}
                                    </button>
                                  )}
                                  {g.mergeBlocked && (
                                    <span
                                      className="rounded bg-amber-400/15 px-1.5 py-px text-[9.5px] text-amber-200"
                                      title="已手动拆分，禁止自动合并该对；可在右键菜单恢复自动合并"
                                      data-testid="row-merge-blocked-tag"
                                    >
                                      已拆分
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
                                {hasMembers && (
                                  <div
                                    className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[10px] text-sky-200/80"
                                    title={[
                                      `已合并 ${g.members.length} 个随机 MAC 成员`,
                                      mergeReason ? `依据：${mergeReason}` : '',
                                    ]
                                      .filter(Boolean)
                                      .join(' · ')}
                                    data-testid="row-merged-members-line"
                                  >
                                    <GitMerge size={10} className="shrink-0 text-sky-300/80" />
                                    <span className="truncate font-mono">{memberIps.join(' · ') || '—'}</span>
                                    {mergeReason && (
                                      <span className="hidden truncate text-slate-500 xl:inline">
                                        {mergeAutoLabel(g.mergeSource || 'auto')}
                                        {g.mergeConfidence ? ` · ${mergeConfidenceLabel(g.mergeConfidence)}置信度` : ''} · {mergeReason}
                                      </span>
                                    )}
                                    {hasMembers && (
                                      <button
                                        type="button"
                                        onClick={(e) => {
                                          e.stopPropagation()
                                          setExpanded((prev) => ({ ...prev, [g.key]: !prev[g.key] }))
                                        }}
                                        className="shrink-0 rounded px-1 py-px text-[9.5px] text-sky-300/90 hover:bg-sky-400/15"
                                        data-testid="row-merge-expand"
                                      >
                                        {isExpanded ? '收起' : '成员'}
                                      </button>
                                    )}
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
                            {hasMembers && memberIps.length > 0 && (
                              <div
                                className="truncate text-[10.5px] text-sky-300/80"
                                title={`合并成员 IP：${memberIps.join(' · ')}`}
                              >
                                {memberIps.join(' · ')}
                              </div>
                            )}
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
                            ) : !merged && !hasMembers ? (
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
                                online ? 'bg-emerald-400/12 text-emerald-300' : 'bg-slate-500/15 text-slate-400',
                              ].join(' ')}
                              title={
                                hasMembers
                                  ? `聚合在线状态：${online ? '至少一个成员在线' : '全部成员离线'}`
                                  : undefined
                              }
                            >
                              <span className={`h-1.5 w-1.5 rounded-full ${online ? 'bg-emerald-400' : 'bg-slate-500'}`} />
                              {online ? '在线' : '离线'}
                            </span>
                          </td>
                          <td className="px-2.5 py-3 text-[11.5px] text-slate-400">
                            <div className="truncate" title={online ? formatDuration(uptime) : undefined}>{online ? formatDuration(uptime) : '—'}</div>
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
                                title={wolTitle}
                                disabled={!wolAllowed}
                                onClick={() => onWake(d)}
                              >
                                {tailnet ? <WifiOff size={13} /> : <Power size={13} />}
                              </IconBtn>
                              <IconBtn title="查看在线历史" onClick={() => onViewHistory(d)}>
                                <History size={13} />
                              </IconBtn>
                              {onSsh && (
                                <IconBtn title="SSH 终端 / 文件" data-testid="row-ssh-action" onClick={() => onSsh(d)}>
                                  <Terminal size={13} />
                                </IconBtn>
                              )}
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
                              {linksAvailable && !selfGroup && (merged || tailnet || d.link || g.link) && (
                                <IconBtn
                                  title={merged || d.link || g.link ? '管理 Tailscale 关联（解除 / 改关联）' : '关联到局域网设备'}
                                  data-testid="row-link-action"
                                  onClick={(e) => {
                                    const r = (e.currentTarget as HTMLElement).getBoundingClientRect()
                                    openRowMenu({ x: r.left, y: r.bottom + 4 }, d, g)
                                  }}
                                >
                                  <Link2 size={13} />
                                </IconBtn>
                              )}
                              {mergesAvailable && !tailnet && !selfGroup && (
                                <IconBtn
                                  title={hasMembers || g.mergeBlocked ? '管理合并（拆分 / 合并 / 恢复自动）' : '合并到其他局域网设备'}
                                  data-testid="row-merge-action"
                                  onClick={(e) => {
                                    const r = (e.currentTarget as HTMLElement).getBoundingClientRect()
                                    openRowMenu({ x: r.left, y: r.bottom + 4 }, d, g)
                                  }}
                                >
                                  <GitMerge size={13} />
                                </IconBtn>
                              )}
                            </div>
                          </td>
                        </tr>
                        {isExpanded && hasMembers && (
                          <tr className="border-t border-white/5 bg-sky-400/[0.015]" data-testid="merge-member-rows">
                            <td colSpan={8} className="px-4 py-2 xl:px-5">
                              <div className="ml-[46px] flex flex-col gap-1">
                                {g.members.map((m) => (
                                  <MemberRow
                                    key={m.id}
                                    m={m}
                                    primary={d}
                                    onView={() =>
                                      onViewHistory(
                                        m.device ?? ({ id: m.id, ip: m.ip, mac: m.mac, hostname: m.hostname, name: m.name } as Device),
                                      )
                                    }
                                    onSplit={() => {
                                      const member = devices.find((x) => x.id === m.id) ?? ({ id: m.id, ip: m.ip, mac: m.mac, hostname: m.hostname } as Device)
                                      void mergeActions.unlink(d, member)
                                    }}
                                  />
                                ))}
                              </div>
                            </td>
                          </tr>
                        )}
                      </FragmentRow>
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

      {/* Merge members popover (anchored to the "×N" badge) */}
      {membersOpen && (() => {
        const g = groups.find((x) => x.key === membersOpen)
        if (!g || g.members.length === 0) return null
        return (
          <MergeMembersPopover
            group={g}
            onClose={() => setMembersOpen(null)}
            onView={(m) =>
              onViewHistory(m.device ?? ({ id: m.id, ip: m.ip, mac: m.mac, hostname: m.hostname, name: m.name } as Device))
            }
            onSplit={(m) => {
              const member = devices.find((x) => x.id === m.id) ?? ({ id: m.id, ip: m.ip, mac: m.mac, hostname: m.hostname } as Device)
              void mergeActions.unlink(g.device, member)
            }}
          />
        )
      })()}

      {/* Row menu: LAN ↔ Tailscale links + duplicate-device merges */}
      <ContextMenu
        point={rowMenu && rowMenuItems.length > 0 ? rowMenu.point : null}
        title={rowMenu ? `${deviceTitle(rowMenu.device)} · 设备关联与合并` : undefined}
        items={rowMenu ? rowMenuItems : []}
        onClose={() => setRowMenu(null)}
      />
    </div>
  )
}

/** Wraps a table row + its optional expanded member rows (single tbody child). */
function FragmentRow({ children }: { children: React.ReactNode }) {
  return <>{children}</>
}

/** One merged random-MAC member row (desktop expanded section). */
function MemberRow({
  m,
  primary,
  onView,
  onSplit,
}: {
  m: GroupMember
  primary: Device
  onView: () => void
  onSplit: () => void
}) {
  const meta = deviceMeta(m.type)
  const Icon = meta.icon
  const online = m.online || m.device?.online === true
  const desc = [
    mergeAutoLabel(m.merge_source),
    m.merge_confidence ? `${mergeConfidenceLabel(m.merge_confidence)}置信度` : '',
    m.merge_reason,
  ]
    .filter(Boolean)
    .join(' · ')
  return (
    <div
      className="flex min-w-0 items-center gap-2 rounded-lg border border-white/6 bg-white/[0.02] px-2.5 py-1.5 text-[11.5px]"
      data-testid="merge-member-row"
      data-device-id={m.id}
      data-primary-id={primary.id}
    >
      <span
        className="flex h-6 w-6 shrink-0 items-center justify-center rounded-lg border"
        style={{
          borderColor: online ? `${meta.color}66` : '#47556955',
          background: online ? `${meta.color}1a` : '#47556914',
        }}
      >
        <Icon size={12} style={{ color: online ? meta.color : '#64748b' }} />
      </span>
      <button type="button" onClick={onView} className="min-w-0 flex-1 text-left hover:text-cyan-200">
        <span className="truncate font-medium text-slate-200">{memberTitle(m)}</span>
        <span className="ml-1.5 font-mono text-[10.5px] text-slate-400">{m.ip || '—'}</span>
        <span className="ml-1.5 truncate font-mono text-[10px] text-slate-500">{m.mac}</span>
      </button>
      {m.isRandomMac && (
        <span className="shrink-0 rounded bg-sky-400/15 px-1.5 py-px text-[9.5px] text-sky-200" title="本地管理位为 1 的随机 MAC">
          随机 MAC
        </span>
      )}
      {m.tailnet && (
        <span className="inline-flex shrink-0 items-center gap-0.5 rounded bg-teal-400/15 px-1.5 py-px text-[9.5px] text-teal-200" title={`已关联 Tailscale ${m.tailnet.ip}`}>
          <Waypoints size={9} /> Tailscale
        </span>
      )}
      <span
        className={[
          'shrink-0 rounded px-1.5 py-px text-[9.5px]',
          online ? 'bg-emerald-400/12 text-emerald-300' : 'bg-slate-500/15 text-slate-400',
        ].join(' ')}
      >
        {online ? '在线' : '离线'}
      </span>
      {desc && (
        <span className="hidden max-w-[280px] shrink-0 truncate text-[10px] text-slate-500 xl:inline" title={desc}>
          {desc}
        </span>
      )}
      <button
        type="button"
        onClick={onSplit}
        data-testid="merge-member-split"
        className="flex shrink-0 items-center gap-1 rounded-md border border-amber-300/25 bg-amber-400/10 px-1.5 py-0.5 text-[10px] text-amber-100 hover:bg-amber-400/20"
        title="拆分该成员（不再自动合并到主设备）"
      >
        <Split size={10} /> 拆分
      </button>
    </div>
  )
}

/** Popover listing a merge group's members (MAC / IP / online / reason + split). */
function MergeMembersPopover({
  group,
  onClose,
  onView,
  onSplit,
}: {
  group: DeviceGroup
  onClose: () => void
  onView: (m: GroupMember) => void
  onSplit: (m: GroupMember) => void
}) {
  return (
    <div
      className="fixed inset-0 z-[1090] flex items-center justify-center bg-black/40 p-3 backdrop-blur-[1px] md:bg-transparent md:backdrop-blur-0"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
      data-testid="merge-members-popover"
      role="dialog"
      aria-label="合并成员"
    >
      <div className="glass-strong max-h-[min(70dvh,420px)] w-full max-w-[min(460px,calc(100vw-1rem))] overflow-y-auto rounded-2xl p-3 text-[11px] shadow-[0_20px_60px_-20px_rgba(0,0,0,0.9)] md:absolute md:top-[72px] md:right-4 md:left-auto md:max-h-[min(60vh,360px)] md:w-[400px] md:max-w-[calc(100vw-2rem)]">
        <div className="mb-1.5 flex items-center justify-between gap-2">
          <div className="min-w-0">
            <div className="flex items-center gap-1.5 text-[12.5px] font-semibold text-slate-100">
              <GitMerge size={13} className="text-sky-300" />
              <span className="truncate">{deviceTitle(group.device)}</span>
              <span className="rounded-full bg-sky-400/15 px-1.5 py-px font-mono text-[10px] text-sky-200">
                ×{group.members.length + 1}
              </span>
            </div>
            <div className="mt-0.5 truncate text-[10.5px] text-slate-500">
              同一台设备的随机 MAC 记录已自动合并为一个设备（保留各自历史）
            </div>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭合并成员"
            className="shrink-0 rounded p-1 text-slate-500 hover:bg-white/10 hover:text-slate-200"
          >
            <X size={13} />
          </button>
        </div>
        <div className="mt-1 flex flex-col gap-1.5">
          <div className="flex items-center gap-2 rounded-xl border border-sky-300/20 bg-sky-400/[0.04] px-2.5 py-1.5">
            <span className="rounded bg-sky-400/15 px-1.5 py-px text-[9.5px] font-semibold text-sky-200">主设备</span>
            <span className="truncate font-medium text-slate-100">{deviceTitle(group.device)}</span>
            <span className="truncate font-mono text-[10.5px] text-slate-400">{group.device.ip || '—'}</span>
            <span className="truncate font-mono text-[10px] text-slate-500">{group.device.mac}</span>
          </div>
          {group.members.map((m) => (
            <div
              key={m.id}
              className="rounded-xl border border-white/8 bg-white/[0.025] px-2.5 py-2"
              data-testid="merge-popover-member"
              data-device-id={m.id}
            >
              <div className="flex items-center gap-2">
                <button type="button" onClick={() => onView(m)} className="min-w-0 flex-1 text-left hover:text-cyan-200">
                  <span className="font-medium text-slate-200">{memberTitle(m)}</span>
                  <span className="ml-1.5 font-mono text-[10.5px] text-slate-400">{m.ip || '—'}</span>
                </button>
                {m.isRandomMac && (
                  <span className="shrink-0 rounded bg-sky-400/15 px-1.5 py-px text-[9.5px] text-sky-200">随机 MAC</span>
                )}
                <span
                  className={[
                    'shrink-0 rounded px-1.5 py-px text-[9.5px]',
                    m.online ? 'bg-emerald-400/12 text-emerald-300' : 'bg-slate-500/15 text-slate-400',
                  ].join(' ')}
                >
                  {m.online ? '在线' : '离线'}
                </span>
              </div>
              <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-[10px] text-slate-500">
                <span>MAC {m.mac || '—'}</span>
                {m.vendor && <span>{m.vendor}</span>}
                {m.os && <span>{osLabel(m.os)}</span>}
                {m.model && <span>型号 {m.model}</span>}
              </div>
              {(m.merge_source || m.merge_reason || m.merge_confidence) && (
                <div className="mt-1 text-[10.5px] leading-relaxed text-slate-400">
                  <span className="text-slate-500">合并依据：</span>
                  {mergeAutoLabel(m.merge_source)}
                  {m.merge_confidence ? ` · ${mergeConfidenceLabel(m.merge_confidence)}置信度` : ''}
                  {m.merge_reason ? ` · ${m.merge_reason}` : ''}
                </div>
              )}
              <div className="mt-1.5 flex items-center justify-end gap-1.5">
                <button
                  type="button"
                  onClick={() => onView(m)}
                  className="rounded-lg border border-white/10 bg-white/[0.03] px-2 py-1 text-[10.5px] text-slate-300 hover:border-cyan-300/30 hover:text-cyan-200"
                >
                  查看历史
                </button>
                <button
                  type="button"
                  onClick={() => onSplit(m)}
                  data-testid="merge-popover-split"
                  className="flex items-center gap-1 rounded-lg border border-amber-300/25 bg-amber-400/10 px-2 py-1 text-[10.5px] text-amber-100 hover:bg-amber-400/20"
                >
                  <Split size={10} /> 拆分成员
                </button>
              </div>
            </div>
          ))}
        </div>
        <div className="mt-2 border-t border-white/6 pt-2 text-[10px] leading-relaxed text-slate-500">
          拆分后该成员单独显示，并且不再自动合并到主设备；可在设备右键菜单中「恢复自动合并」。
        </div>
      </div>
    </div>
  )
}

/** Phone-sized device card: icon, title, badges, IP/MAC, type select and tap actions. */
function DeviceCard({
  g,
  lanHostnames,
  linksAvailable,
  mergesAvailable,
  infoOpen,
  expanded,
  onToggleExpand,
  onRename,
  onWake,
  onViewHistory,
  onViewMerged,
  onViewMember,
  onSplitMember,
  onCopy,
  onSetType,
  onMenu,
  onInfoToggle,
  onSsh,
}: {
  g: DeviceGroup
  lanHostnames: Map<string, string>
  linksAvailable: boolean
  mergesAvailable: boolean
  infoOpen: boolean
  expanded: boolean
  onToggleExpand: () => void
  onRename: () => void
  onWake: () => void
  onViewHistory: () => void
  onViewMerged?: () => void
  onViewMember: (m: GroupMember) => void
  onSplitMember: (m: GroupMember) => void
  onCopy: (text: string, label: string) => void
  onSetType: (type: DeviceType) => void
  onMenu: (e: React.MouseEvent) => void
  onInfoToggle: (el: HTMLElement) => void
  onSsh?: () => void
}) {
  const d = g.device
  const tailnet = isTailnet(d)
  const merged = g.tailnet
  const hasMembers = g.members.length > 0
  const meta = deviceMeta(d.type)
  const Icon = meta.icon
  const manual = isManualType(d)
  const online = tailnet ? d.online : g.online
  const osName = osLabel(d.os)
  const OsIcon = osIcon(d.os)
  const hint = typeHintText(d)
  const extras = deviceExtras(d)
  const mergedOs = merged ? osLabel(merged.os) : ''
  const mergedOnline = merged ? merged.online : false
  const linkLabel = g.link ? linkAutoLabel(g.link.source) : merged?.link ? linkAutoLabel(merged.link.source) : ''
  const showLinkAction = linksAvailable && !groupIsSelf(g) && (Boolean(merged) || Boolean(g.link) || tailnet)
  const showMergeAction = mergesAvailable && !tailnet && !groupIsSelf(g)
  const selfGroup = groupIsSelf(g)
  const wolAllowed = canWake(d) && !selfGroup
  const wolTitle = selfGroup
    ? '本机设备不支持 Wake-on-LAN'
    : tailnet
      ? 'Wake-on-LAN 仅支持局域网设备'
      : 'Wake-on-LAN'
  const dupLanTitle = tailnet && !d.name && d.hostname ? lanHostnames.get(d.hostname.trim().toLowerCase()) : undefined
  const uptime =
    d.current_uptime_seconds ??
    (d.online && d.online_since ? Math.max(0, Math.floor(Date.now() / 1000) - d.online_since) : 0)
  const hasInfo = Boolean(hint || extras.length > 0 || d.type_reason)
  const memberIps = g.ips.slice(1)
  const mergeReason = g.mergeReason || g.members.find((m) => m.merge_reason)?.merge_reason
  const btn =
    'flex h-10 min-w-10 flex-1 items-center justify-center gap-1 rounded-xl border border-white/8 bg-white/[0.03] px-2 text-[11.5px] text-slate-300 active:bg-white/[0.08] disabled:opacity-35'
  return (
    <div
      className={[
        'rounded-xl border p-3',
        merged || hasMembers
          ? 'border-teal-300/20 bg-teal-400/[0.03]'
          : tailnet
            ? 'border-teal-300/15 bg-teal-400/[0.03]'
            : 'border-white/8 bg-white/[0.025]',
      ].join(' ')}
      data-device-id={d.id}
      data-network={tailnet ? 'tailnet' : 'lan'}
      data-is-self={selfGroup ? 'true' : undefined}
      data-merged-tailnet-id={merged ? merged.id : undefined}
      data-merged-count={hasMembers ? g.members.length : undefined}
      data-merged-member-ids={hasMembers ? g.members.map((m) => m.id).join(',') : undefined}
      data-testid="device-card"
      onContextMenu={(e) => {
        if (linksAvailable || mergesAvailable) onMenu(e)
      }}
    >
      {/* Header row: tap opens history */}
      <div className="flex cursor-pointer items-start gap-2.5" onClick={onViewHistory}>
        <span className="relative shrink-0">
          <span
            className="flex h-10 w-10 items-center justify-center rounded-xl border-2"
            style={{
              borderColor: online ? `${meta.color}88` : '#47556955',
              background: online ? `${meta.color}1f` : '#47556914',
              boxShadow: online ? `0 0 14px -4px ${meta.color}88` : undefined,
            }}
            aria-label={`类型：${meta.label}`}
          >
            <Icon size={18} strokeWidth={2.1} style={{ color: online ? meta.color : '#64748b' }} />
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
          {hasMembers && (
            <span
              className="absolute -bottom-1.5 -left-1.5 flex h-4 min-w-4 items-center justify-center rounded-full border border-sky-300/60 bg-ink-900 px-0.5 font-mono text-[8.5px] text-sky-200"
              title={`已合并 ${g.members.length} 个随机 MAC 记录`}
            >
              +{g.members.length}
            </span>
          )}
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-1.5 font-medium text-slate-100">
            <span className="truncate text-[13.5px]" title={deviceTitle(d)}>{deviceTitle(d)}</span>
            {d.is_gateway && (
              <span className="rounded bg-cyan-400/15 px-1.5 py-px text-[9.5px] text-cyan-200">网关</span>
            )}
            {selfGroup && <SelfBadge />}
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
            {hasMembers && (
              <span
                className="inline-flex items-center gap-0.5 rounded bg-sky-400/15 px-1.5 py-px text-[9.5px] font-semibold text-sky-200"
                title={mergeReason ? `合并依据：${mergeReason}` : `已合并 ${g.members.length} 个随机 MAC 成员`}
              >
                <Layers size={9} /> ×{g.members.length + 1}
                {g.members.some((m) => m.isRandomMac) ? ' · 随机 MAC' : ''}
              </span>
            )}
            {g.mergeBlocked && (
              <span className="rounded bg-amber-400/15 px-1.5 py-px text-[9.5px] text-amber-200" title="已手动拆分">
                已拆分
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
            {hasMembers && memberIps.length > 0 && <span className="text-sky-200/85">{memberIps.join(' · ')}</span>}
            {merged && <span className="text-teal-200/85">{merged.ip || '—'}</span>}
            {d.mac ? (
              <span className="text-[10.5px] text-slate-500">{d.mac}</span>
            ) : !merged && tailnet ? (
              <span className="truncate text-[10.5px] text-teal-300/60">{d.tailnet_dns_name || 'Tailscale（无 MAC）'}</span>
            ) : null}
            <span
              className={[
                'inline-flex items-center gap-1 rounded-full px-1.5 py-px font-sans text-[10px]',
                online ? 'bg-emerald-400/12 text-emerald-300' : 'bg-slate-500/15 text-slate-400',
              ].join(' ')}
            >
              <span className={`h-1.5 w-1.5 rounded-full ${online ? 'bg-emerald-400' : 'bg-slate-500'}`} />
              {online ? '在线' : '离线'}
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
            {online ? `在线 ${formatDuration(uptime)}` : `最近在线 ${relativeTime(d.last_seen)}`} · 掉线 {d.disconnects ?? 0} 次
            {d.vendor && !tailnet ? ` · ${d.vendor}` : ''}
          </div>
          {dupLanTitle && (
            <div className="mt-0.5 truncate text-[10px] text-teal-300/65">也可能对应局域网设备 {dupLanTitle}</div>
          )}
          {hasMembers && mergeReason && (
            <div className="mt-1 truncate text-[10px] text-sky-200/75" title={`合并依据：${mergeReason}`}>
              合并依据：{mergeAutoLabel(g.mergeSource || 'auto')} · {mergeReason}
            </div>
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

      {/* Merge members (expandable) */}
      {hasMembers && (
        <div className="mt-2" onClick={(e) => e.stopPropagation()}>
          <button
            type="button"
            onClick={onToggleExpand}
            data-testid="card-merge-expand"
            className="flex w-full items-center justify-between rounded-xl border border-sky-300/20 bg-sky-400/[0.05] px-2.5 py-1.5 text-[11px] text-sky-100 active:bg-sky-400/15"
          >
            <span className="flex items-center gap-1.5">
              <GitMerge size={12} /> 已合并 {g.members.length} 个随机 MAC 成员
            </span>
            <span className="text-[10px] text-sky-300/80">{expanded ? '收起' : '展开'}</span>
          </button>
          {expanded && (
            <div className="mt-1.5 flex flex-col gap-1.5" data-testid="card-merge-members">
              {g.members.map((m) => (
                <div
                  key={m.id}
                  className="rounded-xl border border-white/8 bg-white/[0.025] px-2.5 py-1.5"
                  data-testid="merge-member-row"
                >
                  <div className="flex items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => onViewMember(m)}
                      className="min-w-0 flex-1 truncate text-left text-[11.5px] font-medium text-slate-200"
                    >
                      {memberTitle(m)}
                    </button>
                    {m.isRandomMac && (
                      <span className="rounded bg-sky-400/15 px-1.5 py-px text-[9px] text-sky-200">随机 MAC</span>
                    )}
                    <span
                      className={[
                        'rounded px-1.5 py-px text-[9px]',
                        m.online ? 'bg-emerald-400/12 text-emerald-300' : 'bg-slate-500/15 text-slate-400',
                      ].join(' ')}
                    >
                      {m.online ? '在线' : '离线'}
                    </span>
                  </div>
                  <div className="mt-0.5 truncate font-mono text-[10px] text-slate-500">
                    {m.ip || '—'} · {m.mac || '—'}
                  </div>
                  {(m.merge_reason || m.merge_source) && (
                    <div className="mt-0.5 text-[10px] leading-relaxed text-slate-400">
                      {mergeAutoLabel(m.merge_source)}
                      {m.merge_reason ? ` · ${m.merge_reason}` : ''}
                    </div>
                  )}
                  <div className="mt-1 flex justify-end">
                    <button
                      type="button"
                      onClick={() => onSplitMember(m)}
                      data-testid="merge-member-split"
                      className="flex items-center gap-1 rounded-lg border border-amber-300/25 bg-amber-400/10 px-2 py-1 text-[10.5px] text-amber-100 active:bg-amber-400/20"
                    >
                      <Split size={10} /> 拆分成员
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      )}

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
        {onSsh && (
          <button type="button" className={btn} onClick={onSsh} aria-label="SSH 终端 / 文件" data-testid="card-ssh-action">
            <Terminal size={13} /> SSH
          </button>
        )}
        <button
          type="button"
          className={btn}
          disabled={!wolAllowed}
          onClick={onWake}
          aria-label="Wake-on-LAN"
          title={wolTitle}
        >
          {!wolAllowed ? <WifiOff size={13} /> : <Power size={13} />} WOL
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
          onClick={onMenu}
          data-testid="card-link-action"
          className="mt-1.5 flex h-10 w-full items-center justify-center gap-1.5 rounded-xl border border-teal-300/20 bg-teal-400/[0.06] text-[11.5px] text-teal-100 active:bg-teal-400/15"
        >
          <Link2 size={13} />
          {merged || g.link ? '管理 Tailscale 关联（解除 / 改关联）' : '关联到局域网设备 / 恢复自动关联'}
        </button>
      )}
      {showMergeAction && (
        <button
          type="button"
          onClick={onMenu}
          data-testid="card-merge-action"
          className="mt-1.5 flex h-10 w-full items-center justify-center gap-1.5 rounded-xl border border-sky-300/20 bg-sky-400/[0.06] text-[11.5px] text-sky-100 active:bg-sky-400/15"
        >
          <GitMerge size={13} />
          {hasMembers || g.mergeBlocked ? '管理合并（拆分 / 合并 / 恢复自动）' : '合并到其他局域网设备'}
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
  ...rest
}: {
  title: string
  onClick: (e: React.MouseEvent<HTMLButtonElement>) => void
  disabled?: boolean
  children: React.ReactNode
  'data-testid'?: string
}) {
  return (
    <button
      type="button"
      title={title}
      aria-label={title}
      disabled={disabled}
      onClick={onClick}
      {...rest}
      className="rounded-lg p-1.5 text-slate-500 transition-colors hover:bg-white/8 hover:text-cyan-200 disabled:cursor-not-allowed disabled:opacity-35 disabled:hover:bg-transparent disabled:hover:text-slate-500"
    >
      {children}
    </button>
  )
}
