import {
  Apple,
  Box,
  Cpu,
  Globe,
  HardDrive,
  Printer,
  Router,
  Server,
  SquareTerminal,
  Terminal,
  Tv,
  Wifi,
  type LucideIcon,
} from 'lucide-react'
import type { HealthStatus, Ipv6Risk, ServiceKind } from '../api/types'

export interface ServiceKindMeta {
  label: string
  icon: LucideIcon
  color: string
}

export const SERVICE_KIND_META: Record<ServiceKind, ServiceKindMeta> = {
  web: { label: 'Web', icon: Globe, color: '#60a5fa' },
  nas: { label: 'NAS', icon: HardDrive, color: '#34d399' },
  printer: { label: '打印机', icon: Printer, color: '#fb7185' },
  ssh: { label: 'SSH', icon: Terminal, color: '#a78bfa' },
  rdp: { label: '远程桌面', icon: SquareTerminal, color: '#38bdf8' },
  router: { label: '路由器', icon: Router, color: '#67e8f9' },
  media: { label: '媒体', icon: Tv, color: '#f472b6' },
  iot: { label: 'IoT', icon: Cpu, color: '#fbbf24' },
  airplay: { label: 'AirPlay', icon: Apple, color: '#e2e8f0' },
  other: { label: '其他', icon: Box, color: '#94a3b8' },
}

/** Ordered kind filters (matches the backend kind set). */
export const SERVICE_KIND_ORDER: ServiceKind[] = [
  'web',
  'nas',
  'printer',
  'ssh',
  'rdp',
  'router',
  'media',
  'iot',
  'airplay',
  'other',
]

export function serviceKindMeta(kind: string | undefined): ServiceKindMeta {
  if (kind && kind in SERVICE_KIND_META) return SERVICE_KIND_META[kind as ServiceKind]
  return SERVICE_KIND_META.other
}

export interface StatusMeta {
  label: string
  color: string
  bg: string
  ring: string
}

export const HEALTH_STATUS_META: Record<HealthStatus, StatusMeta> = {
  ok: { label: '正常', color: '#34d399', bg: 'bg-emerald-400/15', ring: 'ring-emerald-300/40' },
  warn: { label: '抖动', color: '#fbbf24', bg: 'bg-amber-400/15', ring: 'ring-amber-300/40' },
  down: { label: '不可达', color: '#fb7185', bg: 'bg-rose-400/15', ring: 'ring-rose-300/40' },
  unknown: { label: '未知', color: '#94a3b8', bg: 'bg-slate-400/15', ring: 'ring-slate-300/30' },
}

export function healthStatusMeta(status: string | undefined): StatusMeta {
  if (status && status in HEALTH_STATUS_META) return HEALTH_STATUS_META[status as HealthStatus]
  return HEALTH_STATUS_META.unknown
}

export const IPV6_RISK_META: Record<Ipv6Risk, { label: string; color: string; bg: string; border: string; icon: LucideIcon }> = {
  none: { label: '无暴露风险', color: '#34d399', bg: 'bg-emerald-400/10', border: 'border-emerald-300/30', icon: Wifi },
  low: { label: '低风险', color: '#60a5fa', bg: 'bg-blue-400/10', border: 'border-blue-300/30', icon: Wifi },
  medium: { label: '中风险', color: '#fbbf24', bg: 'bg-amber-400/10', border: 'border-amber-300/35', icon: Server },
  high: { label: '高风险', color: '#fb7185', bg: 'bg-rose-500/12', border: 'border-rose-300/40', icon: Server },
}

export function ipv6RiskMeta(risk: string | undefined) {
  if (risk && risk in IPV6_RISK_META) return IPV6_RISK_META[risk as Ipv6Risk]
  return IPV6_RISK_META.none
}

/** Sensitive ports flagged in the IPv6 listener table. */
export const SENSITIVE_PORTS = new Set([22, 80, 443, 3389, 445, 2080, 18080])

/** Normalize timestamps that may be unix seconds, unix ms, or unix-nano. */
export function normalizeTs(ts: number | string | undefined | null): number | null {
  if (ts == null || ts === '') return null
  const n = typeof ts === 'number' ? ts : Number(ts)
  if (!Number.isFinite(n) || n <= 0) return null
  if (n > 1e15) return Math.floor(n / 1e6) // nanoseconds
  if (n > 1e12) return Math.floor(n / 1000) // milliseconds
  return n
}

/** HH:mm local time from unix seconds. */
export function hhmm(unixSec: number | null | undefined): string {
  const s = normalizeTs(unixSec)
  if (s == null) return ''
  const d = new Date(s * 1000)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

/** MM-DD HH:mm local time for tooltips. */
export function mmddhhmm(unixSec: number | null | undefined): string {
  const s = normalizeTs(unixSec)
  if (s == null) return '—'
  const d = new Date(s * 1000)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

export function fmtMs(v: number | null | undefined, digits = 1): string {
  if (v == null || !Number.isFinite(v)) return '—'
  return `${v.toFixed(digits)} ms`
}

export function fmtPct(v: number | null | undefined, digits = 1): string {
  if (v == null || !Number.isFinite(v)) return '—'
  return `${v.toFixed(digits)}%`
}

export function fmtMbps(v: number | null | undefined, digits = 1): string {
  if (v == null || !Number.isFinite(v)) return '—'
  return `${v.toFixed(digits)}`
}

export function fmtBytes(v: number | null | undefined): string {
  if (v == null || !Number.isFinite(v)) return '—'
  if (v < 1024) return `${Math.round(v)} B`
  if (v < 1024 * 1024) return `${(v / 1024).toFixed(1)} KB`
  if (v < 1024 ** 3) return `${(v / 1024 / 1024).toFixed(1)} MB`
  return `${(v / 1024 ** 3).toFixed(2)} GB`
}

export const RANGES = ['1h', '6h', '24h', '7d'] as const
export type TimeRange = (typeof RANGES)[number]

export const SPEED_RANGES = ['1d', '7d', '30d'] as const
export type SpeedRange = (typeof SPEED_RANGES)[number]

export const RANGE_LABELS: Record<string, string> = {
  '1h': '1 小时',
  '6h': '6 小时',
  '24h': '24 小时',
  '7d': '7 天',
  '1d': '1 天',
  '30d': '30 天',
}

/** Sprint command for SSH services. */
export function sshCommand(ip: string, port?: number): string {
  if (!ip) return ''
  return port && port !== 22 ? `ssh -p ${port} ${ip}` : `ssh ${ip}`
}
