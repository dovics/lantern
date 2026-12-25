import { Handle, Position, type Node, type NodeProps } from '@xyflow/react'
import { Waypoints } from 'lucide-react'
import { TAILNET_COLOR } from '../lib/deviceMeta'

export type TailnetHubData = {
  tailnet?: string
  selfIp?: string
  selfHostname?: string
  online?: number
  count?: number
  available?: boolean
  reason?: string
  lastSyncAt?: number
} & Record<string, unknown>

export type TailnetHubNodeType = Node<TailnetHubData, 'tailnetHub'>

/** Central card of the Tailscale topology view: tailnet / MagicDNS / self IP. */
export function TailnetHubNode({ data }: NodeProps<TailnetHubNodeType>) {
  const { tailnet, selfIp, selfHostname, online, count, available = true, reason, lastSyncAt } = data
  const lastSync = lastSyncAt
    ? lastSyncAt > 1e12
      ? Math.floor(lastSyncAt / 1000)
      : lastSyncAt
    : undefined
  return (
    <div
      className="glass-strong pointer-events-none w-[224px] rounded-2xl px-3.5 py-3 select-none"
      style={{
        borderColor: `${TAILNET_COLOR}55`,
        boxShadow: `0 0 0 1px ${TAILNET_COLOR}33, 0 14px 40px -18px ${TAILNET_COLOR}aa, inset 0 1px 0 0 rgb(255 255 255 / 0.06)`,
      }}
      data-testid="tailnet-hub"
      title={`Tailscale tailnet${tailnet ? ` · ${tailnet}` : ''}${selfIp ? ` · 本机 ${selfIp}` : ''}`}
    >
      <Handle id="top" type="source" position={Position.Top} isConnectable={false} />
      <Handle id="right" type="source" position={Position.Right} isConnectable={false} />
      <Handle id="bottom" type="source" position={Position.Bottom} isConnectable={false} />
      <Handle id="left" type="source" position={Position.Left} isConnectable={false} />
      <div className="flex items-start gap-2.5">
        <span
          className="relative flex h-10 w-10 shrink-0 items-center justify-center rounded-full border-2"
          style={{
            borderColor: `${TAILNET_COLOR}99`,
            background: `radial-gradient(circle at 35% 25%, ${TAILNET_COLOR}3d, rgb(7 11 20 / 0.92))`,
            boxShadow: `0 0 18px -2px ${TAILNET_COLOR}99`,
          }}
        >
          <Waypoints size={18} style={{ color: TAILNET_COLOR }} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            <span className="truncate text-[13px] font-semibold tracking-tight text-teal-50">Tailscale tailnet</span>
            {!available && (
              <span className="shrink-0 rounded bg-slate-400/15 px-1.5 py-px text-[9.5px] text-slate-300">不可用</span>
            )}
          </div>
          <div className="mt-0.5 truncate font-mono text-[10.5px] text-teal-200/75" title={tailnet}>
            {tailnet || 'MagicDNS 未知'}
          </div>
          <div className="mt-0.5 truncate font-mono text-[10px] text-slate-400" title={selfHostname ? `${selfHostname} · ${selfIp ?? ''}` : selfIp}>
            本机 {selfHostname ? `${selfHostname} · ` : ''}
            {selfIp || '—'}
          </div>
        </div>
      </div>
      <div className="mt-2 flex items-center justify-between gap-2 border-t border-white/5 pt-1.5 text-[10px] text-slate-500">
        <span className="truncate">
          <span className="font-semibold text-teal-200">{count ?? 0}</span> 节点
          {online != null ? ` · ${online} 在线` : ''}
        </span>
        {available ? (
          lastSync ? (
            <span className="shrink-0" title="上次同步">
              同步 {relativeSync(lastSync)}
            </span>
          ) : null
        ) : (
          <span className="max-w-[100px] truncate text-slate-400" title={reason}>
            {reason || '当前不可用'}
          </span>
        )}
      </div>
    </div>
  )
}

function relativeSync(unixSec: number): string {
  const diff = Math.max(0, Math.floor(Date.now() / 1000 - unixSec))
  if (diff < 60) return '刚刚'
  if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`
  return `${Math.floor(diff / 3600)} 小时前`
}
