import { Handle, Position, type Node, type NodeProps } from '@xyflow/react'
import { Waypoints } from 'lucide-react'
import type { TailscaleSystemStatus } from '../api/types'
import type { TailnetZone } from '../lib/layout'
import { TAILNET_COLOR } from '../lib/deviceMeta'

export type TailnetZoneData = TailnetZone & {
  tailscale?: TailscaleSystemStatus
} & Record<string, unknown>

export type TailnetZoneNodeType = Node<TailnetZoneData, 'tailnetZone'>

export type TailnetHubData = {
  tailnet?: string
  online?: number
  count?: number
  selfIp?: string
} & Record<string, unknown>

/**
 * Non-interactive backdrop panel drawn behind all Tailscale tailnet nodes.
 * Labels the group as a separate network (teal, dashed) so it's never
 * confused with LAN devices.
 */
export function TailnetZoneNode({ data }: NodeProps<TailnetZoneNodeType>) {
  const ts = data.tailscale
  const online = ts?.online_count ?? data.online
  const total = ts?.peer_count ?? data.count
  const tailnet = ts?.tailnet || ts?.magic_dns_suffix
  const lastSync = parseNum(ts?.last_sync_at)
  const selfIp = ts?.self_ip
  const available = ts?.available !== false

  return (
    <div
      className="pointer-events-none relative select-none"
      style={{ width: data.width, height: data.height }}
      data-testid="tailnet-zone"
    >
      {/* backdrop */}
      <div
        className="absolute inset-0 rounded-[28px] border border-dashed"
        style={{
          borderColor: `${TAILNET_COLOR}40`,
          background: `linear-gradient(160deg, ${TAILNET_COLOR}12 0%, rgba(7,11,20,0.35) 60%, rgba(7,11,20,0.18) 100%)`,
          boxShadow: `inset 0 0 60px -24px ${TAILNET_COLOR}55`,
        }}
      />
      {/* header label */}
      <div className="absolute top-3 left-4 flex max-w-[calc(100%-32px)] items-center gap-2 text-[11px]">
        <span
          className="flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-[11px] font-semibold tracking-wide text-teal-100"
          style={{ borderColor: `${TAILNET_COLOR}55`, background: `${TAILNET_COLOR}1c` }}
        >
          <Waypoints size={12} className="text-teal-300" />
          Tailscale
          <span className="font-normal text-teal-200/80">
            {total} 节点{online != null ? ` · ${online} 在线` : ''}
          </span>
        </span>
        {tailnet && (
          <span className="truncate font-mono text-[10px] text-teal-200/60" title={tailnet}>
            {tailnet}
          </span>
        )}
        {selfIp && (
          <span className="hidden truncate font-mono text-[10px] text-teal-200/50 xl:inline" title={`本机 tailnet IP ${selfIp}`}>
            本机 {selfIp}
          </span>
        )}
        {!available && (
          <span
            className="truncate rounded-full border border-slate-400/25 bg-slate-400/10 px-2 py-0.5 text-[10px] text-slate-400"
            title={ts?.reason || ts?.error || 'Tailscale 当前不可用'}
          >
            Tailscale 不可用{ts?.reason ? `：${ts.reason}` : ''}
          </span>
        )}
        {available && lastSync && (
          <span className="hidden truncate text-[10px] text-teal-200/45 lg:inline" title="上次同步">
            同步 {relativeSync(lastSync)}
          </span>
        )}
      </div>
    </div>
  )
}

function parseNum(v: number | string | undefined | null): number | null {
  if (v == null) return null
  const n = typeof v === 'number' ? v : Number(v)
  return Number.isFinite(n) && n > 0 ? n : null
}

function relativeSync(unixSec: number): string {
  const diff = Math.max(0, Math.floor(Date.now() / 1000 - unixSec))
  if (diff < 60) return '刚刚'
  if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`
  return `${Math.floor(diff / 3600)} 小时前`
}

/** Hub node: sits inside the zone and is the source of tailnet edges. */
export function TailnetHubNode({ data }: NodeProps<Node<TailnetHubData, 'tailnetHub'>>) {
  const { tailnet, online, count, selfIp } = data
  return (
    <div
      className="glass-strong pointer-events-none flex w-[168px] items-center gap-2.5 rounded-2xl px-3 py-2.5 select-none"
      style={{
        borderColor: `${TAILNET_COLOR}55`,
        boxShadow: `0 0 0 1px ${TAILNET_COLOR}33, 0 12px 34px -16px ${TAILNET_COLOR}aa`,
      }}
      data-testid="tailnet-hub"
      title={`Tailscale tailnet${tailnet ? ` · ${tailnet}` : ''}${selfIp ? ` · 本机 ${selfIp}` : ''}`}
    >
      <span
        className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl border"
        style={{ borderColor: `${TAILNET_COLOR}66`, background: `${TAILNET_COLOR}1f`, color: TAILNET_COLOR }}
      >
        <Waypoints size={17} />
      </span>
      <span className="min-w-0">
        <span className="block truncate text-[12px] font-semibold text-teal-100">Tailscale</span>
        <span className="block truncate text-[10px] text-teal-200/70">
          {count ?? 0} 节点{online != null ? ` · ${online} 在线` : ''}
        </span>
      </span>
      <Handle id="right" type="source" position={Position.Right} isConnectable={false} />
    </div>
  )
}
