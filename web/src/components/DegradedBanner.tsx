import { useState } from 'react'
import { ChevronDown, ChevronUp, ShieldAlert } from 'lucide-react'
import type { Capabilities } from '../api/types'

interface DegradedBannerProps {
  capabilities?: Capabilities
  degraded?: boolean
}

const CAP_LABELS: { key: keyof Capabilities; label: string; impact: string }[] = [
  { key: 'arp', label: 'ARP 扫描', impact: '无法主动做 /24 ARP 发现，仅能读邻居表' },
  { key: 'icmp', label: 'ICMP 探测', impact: '无法发 ICMP 探活，改用 TCP 兜底端口探测' },
  { key: 'neighbor', label: '邻居表', impact: '无法读取 ARP/邻居表，设备发现能力大幅下降' },
  { key: 'mdns', label: 'mDNS', impact: '无法通过 mDNS 发现主机名与服务' },
  { key: 'ssdp', label: 'SSDP', impact: '无法通过 SSDP 发现 UPnP 设备与网关' },
  { key: 'tcp_probe', label: 'TCP 探活', impact: '无法做 TCP 兜底探活' },
  { key: 'upnp', label: 'UPnP', impact: '无法读写路由器端口映射与公网 IP' },
]

function reasonFor(caps: Capabilities | undefined, key: keyof Capabilities): string | undefined {
  if (!caps) return undefined
  const entry = caps[key]
  if (entry && typeof entry === 'object' && 'available' in entry) {
    return (entry as { available: boolean; reason?: string }).reason
  }
  return undefined
}

function availableFor(caps: Capabilities | undefined, key: keyof Capabilities): boolean | undefined {
  if (!caps) return undefined
  const entry = caps[key]
  if (entry && typeof entry === 'object' && 'available' in entry) {
    return (entry as { available: boolean }).available
  }
  return undefined
}

/**
 * Non-dismissible alert strip shown whenever the backend reports degraded
 * capabilities (e.g. missing NET_RAW -> ARP/ICMP unavailable). Lists the
 * reasons and the affected features; expandable for full detail.
 */
export function DegradedBanner({ capabilities, degraded }: DegradedBannerProps) {
  const [expanded, setExpanded] = useState(false)
  const isDegraded = degraded ?? capabilities?.degraded ?? false
  if (!isDegraded) return null

  const missing = CAP_LABELS.filter((c) => availableFor(capabilities, c.key) === false)
  const reasons = capabilities?.reasons?.length
    ? capabilities.reasons
    : missing
        .map((c) => `${c.label}：${reasonFor(capabilities, c.key) ?? '不可用'}`)
        .filter(Boolean)

  // Only show items that actually affect discovery availability; upnp's
  // "not initialized" is shown on the UPnP page in a friendly way instead.
  const shownMissing = missing.filter((c) => c.key !== 'upnp')

  return (
    <div
      className="relative z-10 flex shrink-0 flex-col gap-1.5 rounded-xl border border-amber-300/35 bg-gradient-to-r from-amber-500/18 via-amber-500/10 to-transparent px-3.5 py-2 text-amber-100"
      role="alert"
      aria-live="assertive"
    >
      <div className="flex items-center gap-2.5">
        <ShieldAlert size={16} className="shrink-0 text-amber-300" />
        <div className="min-w-0 flex-1 text-[12px] leading-snug">
          <span className="font-semibold text-amber-100">能力降级运行</span>
          <span className="text-amber-200/85">
            ：当前缺少原始套接字权限（如 NET_RAW），主动 ARP 扫描与 ICMP 探测不可用；邻居表、mDNS/SSDP 被动监听、TCP 兜底探活与 WOL 仍可用。
          </span>
        </div>
        <button
          type="button"
          onClick={() => setExpanded((v) => !v)}
          className="flex shrink-0 items-center gap-1 rounded-lg border border-amber-300/25 px-2 py-1 text-[11px] text-amber-100 hover:bg-amber-400/15"
          aria-expanded={expanded}
          aria-label={expanded ? '收起降级详情' : '展开降级详情'}
        >
          {expanded ? <ChevronUp size={12} /> : <ChevronDown size={12} />}
          {expanded ? '收起' : '详情'}
        </button>
      </div>

      {expanded && (
        <div className="grid gap-2 border-t border-amber-300/20 pt-2 pl-6 text-[11.5px] md:grid-cols-2">
          <div>
            <div className="mb-1 text-[10.5px] font-semibold tracking-wider text-amber-300/90 uppercase">降级原因</div>
            {reasons.length > 0 ? (
              <ul className="list-inside list-disc space-y-0.5 font-mono text-[11px] text-amber-200/90">
                {reasons.map((r, i) => (
                  <li key={i} className="break-all">
                    {r}
                  </li>
                ))}
              </ul>
            ) : (
              <div className="text-amber-200/80">后端未提供具体原因</div>
            )}
          </div>
          <div>
            <div className="mb-1 text-[10.5px] font-semibold tracking-wider text-amber-300/90 uppercase">受影响功能</div>
            {shownMissing.length > 0 ? (
              <ul className="space-y-0.5 text-amber-200/90">
                {shownMissing.map((c) => (
                  <li key={String(c.key)}>
                    <span className="font-medium text-amber-100">{c.label}</span>
                    <span className="text-amber-200/70"> — {c.impact}</span>
                  </li>
                ))}
              </ul>
            ) : (
              <div className="text-amber-200/80">数据库或 monitor 状态异常</div>
            )}
          </div>
        </div>
      )}
    </div>
  )
}
