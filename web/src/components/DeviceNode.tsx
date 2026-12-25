import { Handle, Position, type Node, type NodeProps } from '@xyflow/react'
import { Check, Copy, History, Power, WifiOff } from 'lucide-react'
import { useEffect, useState } from 'react'
import type { Device } from '../api/types'
import { deviceMeta, formatDuration, formatTime, relativeTime } from '../lib/deviceMeta'

export interface DeviceNodeData extends Record<string, unknown> {
  device: Device
  highlighted?: boolean
  dimmed?: boolean
  /** increments whenever an SSE update touches this device to trigger a bump */
  pulseKey?: number
  onRequestRename?: (device: Device) => void
}

export type DeviceNodeType = Node<DeviceNodeData, 'device'>

const HANDLES: { id: string; position: Position }[] = [
  { id: 'top', position: Position.Top },
  { id: 'right', position: Position.Right },
  { id: 'bottom', position: Position.Bottom },
  { id: 'left', position: Position.Left },
]

export function DeviceNode({ data }: NodeProps<DeviceNodeType>) {
  const { device, highlighted, dimmed, pulseKey } = data
  const meta = deviceMeta(device.type)
  const Icon = meta.icon
  const online = device.online
  const [copied, setCopied] = useState(false)
  const [bump, setBump] = useState(false)

  // Pulse the card briefly whenever the backend pushes an update for it.
  useEffect(() => {
    if (!pulseKey) return
    setBump(true)
    const t = window.setTimeout(() => setBump(false), 800)
    return () => window.clearTimeout(t)
  }, [pulseKey])

  const accent = online ? meta.color : '#64748b'
  const title = device.name || device.hostname || device.ip || device.mac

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
      className={[
        'lantern-node-ring group relative w-[224px] rounded-2xl px-3.5 py-3 transition-all duration-300',
        online ? 'glass' : 'glass opacity-60 saturate-50',
        highlighted ? 'glow-border-cyan' : '',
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
      title={`${title} · 双击重命名 · 右键更多操作`}
      data-device-id={device.id}
      data-online={online ? 'true' : 'false'}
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
        {/* Icon medallion with pulse ring */}
        <div className="relative mt-0.5 flex h-10 w-10 shrink-0 items-center justify-center">
          {online && (
            <span
              className="animate-pulse-ring absolute inset-0 rounded-full"
              style={{ boxShadow: `0 0 0 2px ${accent}99` }}
            />
          )}
          <div
            className="relative flex h-10 w-10 items-center justify-center rounded-full border"
            style={{
              borderColor: `${accent}66`,
              background: online
                ? `radial-gradient(circle at 35% 25%, ${accent}33, rgb(7 11 20 / 0.9))`
                : 'rgb(15 23 42 / 0.9)',
              boxShadow: online ? `0 0 18px -2px ${accent}88` : 'none',
            }}
          >
            <Icon size={18} strokeWidth={1.9} style={{ color: online ? accent : '#94a3b8' }} />
          </div>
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
          <div className="flex items-center gap-1.5 pr-10">
            <div
              className={[
                'truncate text-[13px] font-semibold tracking-tight',
                online ? 'text-slate-50' : 'text-slate-400',
              ].join(' ')}
            >
              {title}
            </div>
            {device.is_gateway && (
              <span className="shrink-0 rounded bg-cyan-400/15 px-1.5 py-px text-[9.5px] font-medium text-cyan-200">
                网关
              </span>
            )}
          </div>
          <div className="mt-0.5 flex items-center gap-1.5 font-mono text-[11px] text-slate-400">
            <span className={online ? 'text-slate-300' : ''}>{device.ip || '—'}</span>
            {online ? (
              <span className="text-emerald-300/80">在线</span>
            ) : (
              <span className="inline-flex items-center gap-0.5 text-slate-500">
                <WifiOff size={10} /> 离线
              </span>
            )}
          </div>
          <div className="mt-0.5 truncate font-mono text-[10px] text-slate-500">{device.mac}</div>
          <div className="truncate text-[10.5px] text-slate-500">
            {[device.vendor, device.hostname && device.hostname !== title ? device.hostname : '']
              .filter(Boolean)
              .join(' · ') || meta.label}
          </div>
        </div>

        {/* Hover quick actions */}
        <div className="absolute top-2 right-2 flex items-center gap-0.5 opacity-0 transition-opacity group-hover:opacity-100 focus-within:opacity-100">
          <button
            type="button"
            className="rounded-md p-1 text-slate-400 hover:bg-white/10 hover:text-cyan-200"
            title={copied ? '已复制' : '复制 IP'}
            aria-label="复制 IP"
            onClick={(e) => copyValue(device.ip, e)}
          >
            {copied ? <Check size={13} /> : <Copy size={13} />}
          </button>
          <button
            type="button"
            className="rounded-md p-1 text-slate-400 hover:bg-white/10 hover:text-cyan-200"
            title="查看在线历史"
            aria-label="查看在线历史"
            onClick={dispatch('lantern:history')}
          >
            <History size={13} />
          </button>
          <button
            type="button"
            className="rounded-md p-1 text-slate-400 hover:bg-white/10 hover:text-cyan-200"
            title="Wake-on-LAN"
            aria-label="Wake-on-LAN"
            onClick={dispatch('lantern:wol')}
          >
            <Power size={13} />
          </button>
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
          <span className="shrink-0 truncate text-slate-600" title={device.note || device.vendor}>
            {device.note || device.vendor || '—'}
          </span>
        </div>
      </div>

      {/* Highlight ring */}
      {highlighted && (
        <span className="pointer-events-none absolute -inset-[3px] rounded-[18px] border border-cyan-300/50" />
      )}
    </div>
  )
}
