import {
  Activity,
  AlertTriangle,
  ArrowRightLeft,
  BellRing,
  CheckCircle2,
  CircleAlert,
  Globe,
  Network,
  Router,
  ShieldAlert,
  ShieldCheck,
  Wifi,
  type LucideIcon,
} from 'lucide-react'
import type { SecurityRisk, SecuritySeverity } from '../api/types'

export interface RiskMeta {
  label: string
  color: string
  /** tailwind bg/border classes */
  bg: string
  border: string
  text: string
  icon: LucideIcon
}

export const SECURITY_RISK_META: Record<SecurityRisk, RiskMeta> = {
  none: { label: '未发现异常', color: '#34d399', bg: 'bg-emerald-400/[0.07]', border: 'border-emerald-300/30', text: 'text-emerald-200', icon: ShieldCheck },
  low: { label: '低风险', color: '#60a5fa', bg: 'bg-blue-400/[0.07]', border: 'border-blue-300/30', text: 'text-blue-200', icon: ShieldCheck },
  medium: { label: '中风险', color: '#fbbf24', bg: 'bg-amber-400/[0.08]', border: 'border-amber-300/35', text: 'text-amber-200', icon: ShieldAlert },
  high: { label: '高风险', color: '#fb7185', bg: 'bg-rose-500/[0.10]', border: 'border-rose-300/45', text: 'text-rose-200', icon: ShieldAlert },
}

export function securityRiskMeta(risk: string | undefined | null): RiskMeta {
  if (risk && risk in SECURITY_RISK_META) return SECURITY_RISK_META[risk as SecurityRisk]
  return SECURITY_RISK_META.none
}

export interface SeverityMeta {
  label: string
  color: string
  bg: string
  border: string
  bar: string
}

export const SEVERITY_META: Record<SecuritySeverity, SeverityMeta> = {
  high: { label: '高危', color: '#fb7185', bg: 'bg-rose-400/15', border: 'border-rose-300/40', bar: 'bg-rose-400' },
  medium: { label: '中危', color: '#fbbf24', bg: 'bg-amber-400/15', border: 'border-amber-300/40', bar: 'bg-amber-400' },
  low: { label: '低危', color: '#60a5fa', bg: 'bg-blue-400/15', border: 'border-blue-300/40', bar: 'bg-blue-400' },
  info: { label: '提示', color: '#94a3b8', bg: 'bg-slate-400/15', border: 'border-slate-300/30', bar: 'bg-slate-400' },
}

export function severityMeta(sev: string | undefined | null): SeverityMeta {
  if (sev && sev in SEVERITY_META) return SEVERITY_META[sev as SecuritySeverity]
  return SEVERITY_META.info
}

export const SEVERITY_ORDER: SecuritySeverity[] = ['high', 'medium', 'low', 'info']

export interface SecurityKindMeta {
  label: string
  icon: LucideIcon
  color: string
}

export const SECURITY_KIND_META: Record<string, SecurityKindMeta> = {
  ip_conflict: { label: 'IP 冲突', icon: ArrowRightLeft, color: '#fbbf24' },
  gateway_mac_changed: { label: '网关 MAC 变化', icon: ShieldAlert, color: '#fb7185' },
  rogue_router: { label: '疑似 Rogue 路由器', icon: Router, color: '#fb7185' },
  arp_anomaly: { label: 'ARP 异常', icon: AlertTriangle, color: '#fbbf24' },
  multi_ip: { label: '单 MAC 多 IP', icon: Network, color: '#60a5fa' },
  accepted_gateway: { label: '已接受新网关基线', icon: CheckCircle2, color: '#34d399' },
  exposure: { label: '公网暴露风险', icon: Globe, color: '#fb7185' },
  exposure_risk_changed: { label: '公网暴露风险变化', icon: Globe, color: '#fbbf24' },
  rogue_dhcp: { label: '疑似 Rogue DHCP', icon: Wifi, color: '#fb7185' },
  suspicious_device: { label: '可疑设备', icon: CircleAlert, color: '#fbbf24' },
}

export function securityKindMeta(kind: string | undefined | null): SecurityKindMeta {
  if (kind && kind in SECURITY_KIND_META) return SECURITY_KIND_META[kind as string]
  return { label: kind || '安全事件', icon: Activity, color: '#94a3b8' }
}

export const SECURITY_RANGE_SEC: Record<string, number> = {
  '1h': 3600,
  '6h': 6 * 3600,
  '24h': 24 * 3600,
  '7d': 7 * 86400,
  '30d': 30 * 86400,
}

export const SECURITY_RANGES = ['1h', '6h', '24h', '7d', '30d'] as const
export type SecurityRange = (typeof SECURITY_RANGES)[number]

export const RISK_LABELS: Record<string, string> = {
  none: '无风险',
  low: '低风险',
  medium: '中风险',
  high: '高风险',
}

/** Built-in webhook event fallback (used when GET /api/webhooks/events is unavailable). */
export interface WebhookEventDef {
  event: string
  description: string
  category: string
}

export const WEBHOOK_EVENT_CATEGORIES = ['设备', '公网/IP', 'UPnP', '安全', '健康', '系统'] as const

export const DEFAULT_WEBHOOK_EVENTS: WebhookEventDef[] = [
  { event: '*', description: '全部事件', category: '系统' },
  { event: 'device.online', description: '设备上线', category: '设备' },
  { event: 'device.offline', description: '设备离线', category: '设备' },
  { event: 'device.seen_new', description: '发现新设备（首次出现的 MAC）', category: '设备' },
  { event: 'device.ip_change', description: '设备 IP 变更', category: '设备' },
  { event: 'device.updated', description: '设备信息被修改（改名/备注/类型等）', category: '设备' },
  { event: 'public_ip.changed', description: '公网 IP 变化', category: '公网/IP' },
  { event: 'upnp.created', description: 'UPnP 映射已创建', category: 'UPnP' },
  { event: 'upnp.updated', description: 'UPnP 映射已更新', category: 'UPnP' },
  { event: 'upnp.deleted', description: 'UPnP 映射已删除', category: 'UPnP' },
  { event: 'upnp.rebuilt', description: 'UPnP 自有映射自动重建', category: 'UPnP' },
  { event: 'upnp.degraded', description: 'UPnP 降级（映射表满/写入失败）', category: 'UPnP' },
  { event: 'security.ip_conflict', description: 'ARP 安全：疑似 IP 冲突（同一 IP 多个 MAC）', category: '安全' },
  { event: 'security.gateway_mac_changed', description: 'ARP 安全：网关 MAC 变化', category: '安全' },
  { event: 'security.rogue_router', description: 'ARP 安全：发现非网关设备声称路由器', category: '安全' },
  { event: 'security.arp_anomaly', description: 'ARP 安全：ARP 表异常（同一 MAC 大量 IP）', category: '安全' },
  { event: 'security.multi_ip', description: 'ARP 安全：同一 MAC 对应多个 IP（观察记录）', category: '安全' },
  { event: 'exposure.risk_changed', description: '公网暴露自检风险级别变化', category: '安全' },
  { event: 'health.gateway_down', description: '网络健康：网关连续不可达', category: '健康' },
  { event: 'health.gateway_recovered', description: '网络健康：网关恢复', category: '健康' },
  { event: 'scan.completed', description: '发现扫描完成', category: '系统' },
  { event: 'test', description: '测试投递（POST /api/webhooks/{id}/test）', category: '系统' },
]

export function webhookEventLabel(ev: string, defs: WebhookEventDef[] = DEFAULT_WEBHOOK_EVENTS): string {
  if (ev === '*') return '全部事件'
  const d = defs.find((x) => x.event === ev)
  return d?.description || ev
}

/** Display-friendly category label (UPnP stays uppercase). */
export function webhookCategoryLabel(cat: string): string {
  return cat.toUpperCase() === 'UPNP' ? 'UPnP' : cat
}

/** Categorize an event name when backend doesn't supply a category. */
export function webhookEventCategory(ev: string): string {
  if (ev === '*') return '系统'
  if (ev.startsWith('device.')) return '设备'
  if (ev.startsWith('public_ip.') || ev.startsWith('ip.')) return '公网/IP'
  if (ev.startsWith('upnp.')) return 'UPnP'
  if (ev.startsWith('security.') || ev.startsWith('exposure.')) return '安全'
  if (ev.startsWith('health.')) return '健康'
  return '系统'
}

export const WEBHOOK_EVENT_ICON: LucideIcon = BellRing
