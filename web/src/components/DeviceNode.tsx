import { Handle, Position, useViewport, type Node, type NodeProps } from '@xyflow/react'
import { Check, Copy, EyeOff, History, Layers, Link2, Power, Waypoints, WifiOff } from 'lucide-react'
import { useEffect, useState } from 'react'
import type { Device } from '../api/types'
import {
  canWake,
  deviceExtras,
  deviceMeta,
  deviceTitle,
  formatDuration,
  formatTime,
  isSelf,
  isTailnet,
  osIcon,
  osLabel,
  relativeTime,
  TAILNET_COLOR,
  typeHintText,
} from '../lib/deviceMeta'
import { linkAutoLabel } from '../lib/deviceLinks'
import { SelfBadge } from './SelfBadge'

const BAR_BTN =
  'nodrag nopan flex h-7 w-7 items-center justify-center rounded-full text-slate-300 transition-colors hover:bg-cyan-400/15 hover:text-cyan-100 focus:outline-none focus-visible:ring-2 focus-visible:ring-cyan-300/70'

export interface DeviceNodeData extends Record<string, unknown> {
  device: Device
  /**
   * Combined topology: the linked tailnet record merged into this LAN device.
   * When present the card shows Tailscale info (IP / OS / online) as a second
   * network line while keeping the LAN record as the primary identity.
   */
  mergedTailnet?: Device
  /**
   * Duplicate-device merge group info: secondary random-MAC members folded
   * into this primary card (multi-IP line + "×N" / "随机 MAC" badges).
   */
  mergedMembers?: {
    id: number
    title: string
    ip: string
    mac: string
    online: boolean
    isRandomMac: boolean
    reason?: string
  }[]
  /** Aggregated online state across the merge group (falls back to device.online). */
  groupOnline?: boolean
  /** Tailscale tab only: the name of the LAN merge group this peer is linked to. */
  linkedGroupName?: string
  highlighted?: boolean
  dimmed?: boolean
  /** increments whenever an SSE update touches this device to trigger a bump */
  pulseKey?: number
  onRequestRename?: (device: Device) => void
  /** Board-only: hide this device (by id) on the current custom board. */
  onHide?: (deviceId: number) => void
}

export type DeviceNodeType = Node<DeviceNodeData, 'device'>

const HANDLES: { id: string; position: Position }[] = [
  { id: 'top', position: Position.Top },
  { id: 'right', position: Position.Right },
  { id: 'bottom', position: Position.Bottom },
  { id: 'left', position: Position.Left },
]

export function DeviceNode({ data }: NodeProps<DeviceNodeType>) {
  const { device, mergedTailnet, mergedMembers, groupOnline, linkedGroupName, highlighted, dimmed, pulseKey } = data
  // Zoom of the flow viewport; phones counter-scale the floating action bar so
  // its buttons stay finger-sized even when the graph is zoomed far out.
  const { zoom } = useViewport()
  const invZoom = zoom > 0 ? Math.min(3.5, 1 / zoom) : 1
  const meta = deviceMeta(device.type)
  const Icon = meta.icon
  const online = groupOnline ?? device.online
  const [copied, setCopied] = useState(false)
  const [bump, setBump] = useState(false)
  const merged = mergedTailnet ?? null
  const members = mergedMembers ?? []
  const hasMembers = members.length > 0
  const hasRandomMember = members.some((m) => m.isRandomMac)

  // Pulse the card briefly whenever the backend pushes an update for it.
  useEffect(() => {
    if (!pulseKey) return
    setBump(true)
    const t = window.setTimeout(() => setBump(false), 800)
    return () => window.clearTimeout(t)
  }, [pulseKey])

  const accent = online ? meta.color : '#64748b'
  const title = deviceTitle(device)
  const tailnet = isTailnet(device)
  // 本机 (LANtern host): either row carries is_self; the dual-network group's
  // link uses source "self".
  const self = isSelf(device) || isSelf(merged) || device.link?.source === 'self'
  const wolAllowed = canWake(device) && !self
  const wolTitle = self
    ? '本机设备不支持 Wake-on-LAN'
    : tailnet
      ? 'Wake-on-LAN 仅支持局域网设备（Tailscale 节点不支持）'
      : 'Wake-on-LAN'
  const osName = osLabel(device.os)
  const OsIcon = osIcon(device.os)
  const typeHint = typeHintText(device)
  const extras = deviceExtras(device)
  const mergedOs = merged ? osLabel(merged.os) : ''
  const mergedOnline = merged ? merged.online : false
  const selfLink = device.link?.source === 'self' || merged?.link?.source === 'self'
  const linkInfo = merged && device.link ? linkAutoLabel(device.link.source) : ''
  const memberIps = members.map((m) => m.ip).filter(Boolean)
  // Dual-network cards (LAN device linked to a Tailscale record, or a tailnet
  // peer linked to a LAN device) show BOTH IPs clearly: LAN IP first for LAN
  // groups, then the Tailscale IP on its own line.
  const linkedLanPeer = tailnet && !merged ? device.link?.linked_device ?? null : null
  const linkedLanIp = linkedLanPeer && linkedLanPeer.network !== 'tailnet' ? linkedLanPeer.ip || '' : ''
  const lanIp = tailnet && !merged ? linkedLanIp : device.ip || ''
  const tailnetIp = merged ? merged.ip || '' : tailnet ? device.ip || '' : ''
  const isDual = Boolean(lanIp && tailnetIp)
  const primaryIsLan = !tailnet || Boolean(merged)
  const hasBadges = Boolean(
    device.is_gateway || self || tailnet || merged || hasMembers || (linkedGroupName && !hasMembers),
  )
  const longTitle = title.length > 26
  const veryLongTitle = title.length > 36
  const tooltip = [
    title,
    self ? 'LANtern 本机（同一主机）' : '',
    tailnet ? `Tailscale${osName ? ` · ${osName}` : ''}` : '',
    merged
      ? selfLink
        ? `本机 Tailscale${merged.ip ? ` ${merged.ip}` : ''}${mergedOs ? ` · ${mergedOs}` : ''}（同一主机）`
        : `已关联 Tailscale${merged.ip ? ` ${merged.ip}` : ''}${mergedOs ? ` · ${mergedOs}` : ''}（${linkInfo || '关联'}）`
      : '',
    linkedGroupName ? `对应局域网合并组：${linkedGroupName}` : '',
    hasMembers
      ? `已合并 ${members.length} 个随机 MAC 记录：${members
          .map(
            (m) =>
              `${m.title} ${m.ip || m.mac}${m.online ? ' 在线' : ' 离线'}${m.reason ? `（${m.reason}）` : ''}`,
          )
          .join('；')}`
      : '',
    meta.label,
    typeHint ? `类型依据：${typeHint}` : '',
    extras.join(' · '),
    tailnet ? '右键更多操作' : '双击重命名 · 右键更多操作',
  ]
    .filter(Boolean)
    .join(' · ')

  const copyValue = async (value: string, e: React.MouseEvent) => {
    e.stopPropagation()
    if (!value) return
    try {
      await navigator.clipboard.writeText(value)
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1200)
    } catch {
      /* clipboard unavailable (http origin) */
    }
  }

  const dispatch = (name: string) => (e: React.MouseEvent) => {
    e.stopPropagation()
    window.dispatchEvent(new CustomEvent(name, { detail: device }))
  }

  const uptime = device.current_uptime_seconds ?? (online && device.online_since ? Math.max(0, Math.floor(Date.now() / 1000) - device.online_since) : 0)

  return (
    <div
      className={['group relative w-[224px]', highlighted ? 'lantern-node-selected' : ''].join(' ')}
      style={{ ['--inv-zoom' as string]: invZoom }}
      data-device-id={device.id}
      data-online={online ? 'true' : 'false'}
      data-device-type={device.type}
      data-network={tailnet ? 'tailnet' : 'lan'}
      data-merged-tailnet-id={merged ? merged.id : undefined}
      data-merged-count={hasMembers ? members.length : undefined}
      data-is-self={self ? 'true' : undefined}
    >
    <div
      className={[
        'lantern-node-ring relative rounded-2xl px-3.5 py-3 transition-all duration-300',
        online ? 'glass' : 'glass opacity-60 saturate-50',
        highlighted ? 'glow-border-cyan' : '',
        merged || hasMembers ? 'ring-1 ring-teal-300/35' : tailnet ? 'ring-1 ring-teal-300/25' : '',
        dimmed ? 'opacity-35' : '',
        bump ? 'scale-[1.04]' : highlighted ? 'scale-[1.02]' : '',
      ].join(' ')}
      style={{
        boxShadow: online
          ? `0 0 0 1px ${accent}33, 0 14px 40px -18px ${accent}aa, inset 0 1px 0 0 rgb(255 255 255 / 0.06)`
          : undefined,
      }}
      onDoubleClick={(e) => {
        e.stopPropagation()
        data.onRequestRename?.(device)
      }}
      title={tooltip}
    >
      {/* Hidden connection handles on all four sides */}
      {HANDLES.map((h) => (
        <Handle key={h.id} id={h.id} type="source" position={h.position} isConnectable={false} />
      ))}
      {HANDLES.map((h) => (
        <Handle key={`${h.id}-t`} id={`${h.id}-target`} type="target" position={h.position} isConnectable={false} />
      ))}

      {/* Ambient glow behind the icon */}
      {online && (
        <div
          className="pointer-events-none absolute -inset-px rounded-2xl opacity-60 blur-xl"
          style={{ background: `radial-gradient(circle at 18% 0%, ${accent}40 0%, transparent 62%)` }}
        />
      )}

      <div className="relative flex items-start gap-2.5">
        {/* Icon medallion with pulse ring — colour-coded & enlarged by type */}
        <div className="relative mt-0.5 flex h-11 w-11 shrink-0 items-center justify-center">
          {online && (
            <span
              className="animate-pulse-ring absolute inset-0 rounded-full"
              style={{ boxShadow: `0 0 0 2px ${accent}99` }}
            />
          )}
          <div
            className="relative flex h-11 w-11 items-center justify-center rounded-full border-2"
            style={{
              borderColor: online ? `${accent}99` : '#47556966',
              background: online
                ? `radial-gradient(circle at 35% 25%, ${accent}3d, rgb(7 11 20 / 0.92))`
                : 'rgb(15 23 42 / 0.9)',
              boxShadow: online ? `0 0 18px -2px ${accent}99` : 'none',
            }}
            aria-label={`类型：${meta.label}`}
          >
            <Icon size={20} strokeWidth={2.1} style={{ color: online ? accent : '#94a3b8' }} />
          </div>
          {tailnet && (
            <span
              className="absolute -top-1 -left-1 flex h-5 w-5 items-center justify-center rounded-full border border-teal-300/50 bg-ink-900 text-teal-200 shadow-[0_0_10px_-2px_rgba(45,212,191,0.8)]"
              title={`Tailscale 节点${osName ? ` · ${osName}` : ''}`}
              aria-label={`Tailscale${osName ? ` ${osName}` : ''}`}
            >
              <OsIcon size={11} strokeWidth={2.1} />
            </span>
          )}
          {merged && (
            <span
              className="absolute -top-1 -left-1 flex h-5 w-5 items-center justify-center rounded-full border border-teal-300/50 bg-ink-900 text-teal-200 shadow-[0_0_10px_-2px_rgba(45,212,191,0.8)]"
              title={`已关联 Tailscale${mergedOs ? ` · ${mergedOs}` : ''}${merged.ip ? ` · ${merged.ip}` : ''}`}
              aria-label={`已关联 Tailscale${mergedOs ? ` ${mergedOs}` : ''}`}
              data-testid="node-merged-tailscale-badge"
            >
              <Waypoints size={11} strokeWidth={2.1} />
            </span>
          )}
          {/* Online/offline status dot */}
          <span
            className={[
              'absolute -right-0.5 -bottom-0.5 h-3 w-3 rounded-full border-2 border-ink-900',
              online ? 'bg-emerald-400' : 'bg-slate-600',
            ].join(' ')}
            style={online ? { boxShadow: '0 0 8px rgb(52 211 153 / 0.9)' } : undefined}
          />
        </div>

        <div className="min-w-0 flex-1">
          {/* Title gets its own full-width line(s) so the device name is never
              squeezed by badges; long names wrap up to two lines. */}
          <div
            className={[
              'break-words [overflow-wrap:anywhere] font-semibold leading-snug tracking-tight',
              veryLongTitle ? 'line-clamp-4 text-[10.5px] leading-tight' : longTitle ? 'line-clamp-2 text-[12px]' : 'line-clamp-2 text-[13px]',
              online ? 'text-slate-50' : 'text-slate-400',
            ].join(' ')}
            title={title}
            data-testid="node-title"
          >
            {title}
          </div>
          {hasBadges && (
            <div className="mt-1 flex flex-wrap items-center gap-1" data-testid="node-badges">
              {device.is_gateway && (
                <span className="shrink-0 rounded bg-cyan-400/15 px-1.5 py-px text-[9.5px] font-medium text-cyan-200">
                  网关
                </span>
              )}
              {self && <SelfBadge />}
              {tailnet && (
                <span
                  className="shrink-0 rounded bg-teal-400/15 px-1.5 py-px text-[9.5px] font-semibold text-teal-200"
                  title={`Tailscale tailnet 节点${osName ? ` · ${osName}` : ''}${device.tailnet_dns_name ? ` · ${device.tailnet_dns_name}` : ''}`}
                  style={{ boxShadow: `inset 0 0 0 1px ${TAILNET_COLOR}40` }}
                >
                  Tailscale
                </span>
              )}
              {merged && (
                <span
                  className="inline-flex shrink-0 items-center gap-0.5 rounded bg-teal-400/15 px-1.5 py-px text-[9.5px] font-semibold text-teal-200"
                  title={
                    selfLink
                      ? `本机 Tailscale${mergedOs ? ` · ${mergedOs}` : ''}${merged.tailnet_dns_name ? ` · ${merged.tailnet_dns_name}` : ''}（同一主机）`
                      : `已关联 Tailscale 节点${mergedOs ? ` · ${mergedOs}` : ''}${merged.tailnet_dns_name ? ` · ${merged.tailnet_dns_name}` : ''}${linkInfo ? ` · ${linkInfo}` : ''}`
                  }
                  style={{ boxShadow: `inset 0 0 0 1px ${TAILNET_COLOR}40` }}
                  data-testid="node-merged-tailscale-tag"
                >
                  <Waypoints size={9} /> Tailscale
                </span>
              )}
              {hasMembers && (
                <span
                  className="inline-flex shrink-0 items-center gap-0.5 rounded bg-sky-400/15 px-1.5 py-px text-[9.5px] font-semibold text-sky-200"
                  title={`已自动合并 ${members.length} 个随机 MAC 成员：${members
                    .map((m) => `${m.title} ${m.ip || m.mac}${m.reason ? `（${m.reason}）` : ''}`)
                    .join('；')}`}
                  data-testid="node-merged-members-tag"
                >
                  <Layers size={9} /> ×{members.length + 1}
                  {hasRandomMember ? ' · 随机 MAC' : ''}
                </span>
              )}
              {linkedGroupName && !hasMembers && (
                <span
                  className="inline-flex shrink-0 items-center gap-0.5 rounded bg-teal-400/15 px-1.5 py-px text-[9.5px] font-semibold text-teal-200"
                  title={`对应局域网合并组：${linkedGroupName}`}
                >
                  <Link2 size={9} /> {linkedGroupName}
                </span>
              )}
            </div>
          )}
          {/* Primary IP row: LAN IP for LAN groups (also on dual-network cards),
              Tailscale IP for tailnet-only cards. */}
          {primaryIsLan ? (
            <div className="mt-1 flex items-center gap-1.5 whitespace-nowrap font-mono text-[11px] text-slate-400">
              <span data-testid="node-lan-ip" className={online ? 'text-slate-200' : ''}>
                {lanIp || '—'}
              </span>
              {isDual && (
                <span className="shrink-0 rounded bg-cyan-400/12 px-1 py-px font-sans text-[9px] text-cyan-200/90">局域网</span>
              )}
              {online ? (
                <span className="shrink-0 font-sans text-[10px] text-emerald-300/80">在线</span>
              ) : (
                <span className="inline-flex shrink-0 items-center gap-0.5 font-sans text-[10px] text-slate-500">
                  <WifiOff size={10} /> 离线
                </span>
              )}
            </div>
          ) : (
            <div className="mt-1 flex items-center gap-1.5 whitespace-nowrap font-mono text-[11px] text-slate-400">
              <span data-testid="node-tailnet-ip" className={online ? 'text-teal-200' : 'text-teal-200/70'}>
                {tailnetIp || '—'}
              </span>
              {isDual && (
                <span className="shrink-0 rounded bg-teal-400/12 px-1 py-px font-sans text-[9px] text-teal-200/90">Tailscale</span>
              )}
              {online ? (
                <span className="shrink-0 font-sans text-[10px] text-emerald-300/80">在线</span>
              ) : (
                <span className="inline-flex shrink-0 items-center gap-0.5 font-sans text-[10px] text-slate-500">
                  <WifiOff size={10} /> 离线
                </span>
              )}
            </div>
          )}
          {/* Dual-network: second IP line in the same clear font size. */}
          {primaryIsLan && tailnetIp && (
            <div
              className="mt-1 flex items-center gap-1.5 whitespace-nowrap font-mono text-[11px] text-slate-400"
              title={
                selfLink
                  ? `本机 Tailscale${mergedOs ? ` · ${mergedOs}` : ''}${merged?.tailnet_dns_name ? ` · ${merged.tailnet_dns_name}` : ''}（同一主机）`
                  : `Tailscale${mergedOs ? ` · ${mergedOs}` : ''}${merged?.tailnet_dns_name ? ` · ${merged.tailnet_dns_name}` : ''}${linkInfo ? ` · ${linkInfo}` : ''}`
              }
              data-testid="node-merged-tailnet-line"
            >
              <Waypoints size={10} className="shrink-0 text-teal-300/80" />
              <span data-testid="node-tailnet-ip" className={mergedOnline ? 'text-teal-200' : 'text-teal-200/70'}>
                {tailnetIp || '—'}
              </span>
              <span className="shrink-0 rounded bg-teal-400/12 px-1 py-px font-sans text-[9px] text-teal-200/90">Tailscale</span>
            </div>
          )}
          {!primaryIsLan && lanIp && (
            <div
              className="mt-1 flex items-center gap-1.5 whitespace-nowrap font-mono text-[11px] text-slate-400"
              title={`对应局域网设备 IP：${lanIp}`}
              data-testid="node-linked-lan-line"
            >
              <Link2 size={10} className="shrink-0 text-cyan-300/80" />
              <span data-testid="node-lan-ip" className="text-slate-200">
                {lanIp}
              </span>
              <span className="shrink-0 rounded bg-cyan-400/12 px-1 py-px font-sans text-[9px] text-cyan-200/90">局域网</span>
            </div>
          )}
          {hasMembers && memberIps.length > 0 && (
            <div
              className="mt-1 flex items-center gap-1 truncate font-mono text-[10px] text-sky-200/85"
              title={`合并组成员 IP：${memberIps.join(' · ')}`}
              data-testid="node-merged-members-ips"
            >
              <Layers size={9} className="shrink-0 text-sky-300/80" />
              <span className="truncate">{memberIps.join(' · ')}</span>
            </div>
          )}
          {device.mac ? (
            <div className="mt-0.5 truncate font-mono text-[10px] text-slate-500">{device.mac}</div>
          ) : tailnet && device.tailnet_dns_name ? (
            <div className="mt-0.5 truncate font-mono text-[10px] text-slate-500" title={device.tailnet_dns_name}>
              {device.tailnet_dns_name}
            </div>
          ) : null}
          <div className="truncate text-[10.5px] text-slate-500">
            {tailnet
              ? [osName, device.exit_node ? 'Exit Node' : '', device.tags?.join(' ')]
                  .filter(Boolean)
                  .join(' · ') || meta.label
              : [device.vendor, device.hostname && device.hostname !== title ? device.hostname : '']
                  .filter(Boolean)
                  .join(' · ') || meta.label}
          </div>
          {typeHint && (
            <div className="mt-1 truncate text-[10px] text-slate-400/85" title={`类型依据：${typeHint}`}>
              依据：{typeHint}
            </div>
          )}
          {!typeHint && extras.length > 0 && (
            <div className="mt-1 truncate text-[10px] text-slate-500/90" title={extras.join(' · ')}>
              {extras.join(' · ')}
            </div>
          )}
        </div>
      </div>

      {/* Bottom stats row: services + uptime/disconnects */}
      <div className="relative mt-2.5 space-y-1.5 border-t border-white/5 pt-2">
        <div className="flex items-center justify-between gap-2">
          <div className="flex min-w-0 items-center gap-1">
            {(device.services ?? []).slice(0, 3).map((svc) => (
              <span
                key={svc}
                className="truncate rounded bg-white/5 px-1.5 py-px font-mono text-[9.5px] text-slate-400"
              >
                {svc}
              </span>
            ))}
            {(!device.services || device.services.length === 0) && (
              <span className="text-[10px] text-slate-600">{meta.label}</span>
            )}
            {(device.services?.length ?? 0) > 3 && (
              <span className="text-[9.5px] text-slate-500">+{(device.services?.length ?? 0) - 3}</span>
            )}
          </div>
          <span className="shrink-0 font-mono text-[9.5px] text-slate-500" title="掉线次数">
            ⤓ {device.disconnects ?? 0}
          </span>
        </div>
        <div className="flex items-center justify-between gap-2 text-[10px] text-slate-500">
          {online ? (
            <span className="truncate" title={`本次在线自 ${formatTime(device.online_since)}`}>
              在线 {formatDuration(uptime)}
            </span>
          ) : (
            <span className="truncate" title={formatTime(device.last_seen)}>
              最近在线 {relativeTime(device.last_seen)}
            </span>
          )}
          <span className="shrink-0 truncate text-slate-600" title={device.note || device.vendor || osName}>
            {device.note || device.vendor || (tailnet ? `Tailscale${osName ? ` · ${osName}` : ''}` : '—')}
          </span>
        </div>
      </div>

      {/* Highlight ring */}
      {highlighted && (
        <span className="pointer-events-none absolute -inset-[3px] rounded-[18px] border border-cyan-300/50" />
      )}
    </div>

      {/* Floating quick-action bar BELOW the card (out-of-node, offset).
          Hidden until hover/focus-within; never overlaps the card's text.
          `pt-2` bridges the gap so the pointer can travel to it without
          losing :hover on the group wrapper. */}
      <div className="lantern-node-actions pointer-events-none absolute top-full left-1/2 z-20 -translate-x-1/2 pt-2 opacity-0 transition-all duration-200 group-hover:pointer-events-auto group-hover:opacity-100 group-focus-within:pointer-events-auto group-focus-within:opacity-100">
        <div
          role="toolbar"
          aria-label={`${title} 快捷操作`}
          className="glass-strong flex items-center gap-0.5 rounded-full px-1.5 py-1 shadow-[0_10px_30px_-12px_rgba(0,0,0,0.9)] ring-1 ring-white/10"
        >
          <button
            type="button"
            className={BAR_BTN}
            title={copied ? '已复制' : '复制 IP'}
            aria-label="复制 IP"
            onClick={(e) => copyValue(device.ip, e)}
          >
            {copied ? <Check size={13} className="text-emerald-300" /> : <Copy size={13} />}
          </button>
          <button
            type="button"
            className={BAR_BTN}
            title="查看在线历史"
            aria-label="查看在线历史"
            onClick={dispatch('lantern:history')}
          >
            <History size={13} />
          </button>
          <button
            type="button"
            className={`${BAR_BTN} disabled:cursor-not-allowed disabled:opacity-35 hover:disabled:bg-transparent hover:disabled:text-slate-300`}
            title={wolTitle}
            aria-label="Wake-on-LAN"
            aria-disabled={!wolAllowed}
            disabled={!wolAllowed}
            onClick={dispatch('lantern:wol')}
          >
            <Power size={13} />
          </button>
          {data.onHide && (
            <button
              type="button"
              className={BAR_BTN}
              title="在此面板隐藏该设备"
              aria-label="在此面板隐藏该设备"
              data-testid="node-hide-button"
              onClick={(e) => {
                e.stopPropagation()
                data.onHide?.(device.id)
              }}
            >
              <EyeOff size={13} />
            </button>
          )}
        </div>
      </div>
    </div>
  )
}
