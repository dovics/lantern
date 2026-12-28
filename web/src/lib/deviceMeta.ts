import {
  AppWindow,
  Cpu,
  HardDrive,
  HelpCircle,
  Laptop,
  Monitor,
  Printer,
  Router,
  Smartphone,
  Terminal,
  type LucideIcon,
} from 'lucide-react'
import type { DeviceType } from '../api/types'

export interface DeviceMeta {
  label: string
  icon: LucideIcon
  /** accent colour (hex) used for glow, pulse ring and icon tint */
  color: string
}

/** Accent colour used for Tailscale / tailnet badges and zones (teal). */
export const TAILNET_COLOR = '#2dd4bf'

export const DEVICE_META: Record<DeviceType, DeviceMeta> = {
  router: { label: '路由器', icon: Router, color: '#67e8f9' },
  computer: { label: '电脑', icon: Monitor, color: '#60a5fa' },
  phone: { label: '手机', icon: Smartphone, color: '#a78bfa' },
  iot: { label: 'IoT', icon: Cpu, color: '#fbbf24' },
  printer: { label: '打印机', icon: Printer, color: '#fb7185' },
  nas: { label: 'NAS', icon: HardDrive, color: '#34d399' },
  unknown: { label: '未知设备', icon: HelpCircle, color: '#94a3b8' },
}

export const DEVICE_TYPE_OPTIONS: DeviceType[] = [
  'router',
  'computer',
  'phone',
  'iot',
  'printer',
  'nas',
  'unknown',
]

export function deviceMeta(type: DeviceType | string | undefined): DeviceMeta {
  if (type && type in DEVICE_META) return DEVICE_META[type as DeviceType]
  return DEVICE_META.unknown
}

export function deviceTitle(d: { name?: string; hostname?: string; ip?: string; mac?: string }): string {
  return d.name || d.hostname || d.ip || d.mac || '未知设备'
}

/** True for Tailscale tailnet devices (older backends omit `network` → LAN). */
export function isTailnet(d: { network?: string } | undefined | null): boolean {
  return d?.network === 'tailnet'
}

/** True for the LANtern host itself (older backends omit `is_self` → false). */
export function isSelf(d: { is_self?: boolean } | undefined | null): boolean {
  return d?.is_self === true
}

/**
 * True when the device can receive Wake-on-LAN.
 * LAN devices only: tailnet nodes and the LANtern host itself (本机) cannot.
 */
export function canWake(d: { network?: string; is_self?: boolean } | undefined | null): boolean {
  return !isTailnet(d) && !isSelf(d)
}

/** Normalized OS key from the backend `os` field (linux / windows / macOS / iOS / android ...). */
export function osKey(os: string | undefined | null): string {
  if (!os) return ''
  const s = os.toLowerCase().replace(/\s+/g, '')
  if (s === 'macos' || s === 'darwin' || s === 'mac' || s === 'osx') return 'macos'
  if (s === 'ios' || s === 'ipados') return 'ios'
  if (s === 'android') return 'android'
  if (s === 'windows' || s === 'win') return 'windows'
  if (s === 'linux') return 'linux'
  return s
}

/** Friendly OS label for display, e.g. "macOS", "Linux", "Windows", "iOS", "Android". */
export function osLabel(os: string | undefined | null): string {
  switch (osKey(os)) {
    case 'macos':
      return 'macOS'
    case 'ios':
      return 'iOS'
    case 'android':
      return 'Android'
    case 'windows':
      return 'Windows'
    case 'linux':
      return 'Linux'
    case '':
      return ''
    default:
      return os as string
  }
}

/** Icon matching the OS (only meaningful for tailnet nodes / when os is known). */
export function osIcon(os: string | undefined | null): LucideIcon {
  switch (osKey(os)) {
    case 'macos':
      return Laptop
    case 'windows':
      return AppWindow
    case 'linux':
      return Terminal
    case 'ios':
    case 'android':
      return Smartphone
    default:
      return Monitor
  }
}

/** Small "Tailscale" badge label helper. */
export function networkLabel(network: string | undefined | null): string {
  return network === 'tailnet' ? 'Tailscale' : '局域网'
}

/** Vendor label the backend assigns to locally-administered (randomized) MACs. */
export function isRandomMacVendor(vendor: string | undefined | null): boolean {
  return !!vendor && vendor.includes('随机 MAC')
}

/**
 * Why this device got its current type — shown as small helper text in cards,
 * lists and the detail drawer. Returns null when the backend provides nothing.
 * - manual type: null (a separate "手动指定" badge is rendered instead)
 * - backend `type_reason` when present
 * - randomized MAC with unknown type: a friendly explanation
 */
export function typeHintText(d: {
  type?: string
  vendor?: string
  type_source?: string
  type_reason?: string
  type_confidence?: number
  network?: string
}): string | null {
  if (d.type_source === 'manual') return null
  if (d.type_reason) {
    // Tailnet type reasons just restate the OS ("Tailscale 节点 OS=linux"),
    // which is already shown as an OS icon/label — don't repeat the long text.
    if (d.network === 'tailnet' && /^Tailscale\s*节点\s*OS\s*=/i.test(d.type_reason)) return null
    // Confidence is a coarse 0..1 score; only show when it says something
    // (skip when absent or 1 = manually pinned).
    if (typeof d.type_confidence === 'number' && d.type_confidence > 0 && d.type_confidence < 1) {
      return `${d.type_reason}（置信度 ${Math.round(d.type_confidence * 100)}%）`
    }
    return d.type_reason
  }
  if ((!d.type || d.type === 'unknown') && isRandomMacVendor(d.vendor)) {
    return '随机 MAC（手机/物联网设备常见）'
  }
  return null
}

/** True when the user pinned the type manually. */
export function isManualType(d: { type_source?: string }): boolean {
  return d.type_source === 'manual'
}

/** Extra classification facts (model / OS / open ports / network) for detail views. */
export function deviceExtras(d: {
  model?: string
  os?: string
  open_ports?: number[]
  network?: 'lan' | 'tailnet'
  tailnet_id?: string
  tailnet_dns_name?: string
  tailnet_node_id?: string
  exit_node?: boolean
  tags?: string[]
}): string[] {
  const out: string[] = []
  if (d.model) out.push(`型号 ${d.model}`)
  if (d.os) out.push(`系统 ${osLabel(d.os)}`)
  if (d.open_ports && d.open_ports.length > 0) out.push(`开放端口 ${d.open_ports.join(', ')}`)
  if (d.network === 'tailnet') {
    const id = d.tailnet_id || d.tailnet_node_id
    out.push(id ? `Tailscale 节点 ${id}` : 'Tailscale 设备')
    if (d.tailnet_dns_name) out.push(`MagicDNS ${d.tailnet_dns_name}`)
    if (d.exit_node) out.push('Exit Node')
    if (d.tags && d.tags.length > 0) out.push(d.tags.join(' '))
  }
  return out
}

/** Single-line compact extra summary (for list rows / tooltips). */
export function deviceExtrasLine(d: Parameters<typeof deviceExtras>[0]): string {
  return deviceExtras(d).join(' · ')
}

export function formatTime(unixSec: number | undefined | null): string {
  if (!unixSec) return '—'
  const d = new Date(unixSec * 1000)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getMonth() + 1}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

/** Full date+time for tooltips / detail lines. */
export function formatDateTime(unixSec: number | undefined | null): string {
  if (!unixSec) return '—'
  const d = new Date(unixSec * 1000)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

/** Parse an RFC3339 timestamp (or unix seconds) into a Date, or null. */
export function parseServerTime(value: string | number | null | undefined): Date | null {
  if (value == null || value === '') return null
  if (typeof value === 'number') {
    if (!Number.isFinite(value) || value <= 0) return null
    return new Date(value * 1000)
  }
  const n = Number(value)
  if (Number.isFinite(n) && n > 1e9) return new Date(n * 1000)
  const d = new Date(value)
  return Number.isNaN(d.getTime()) ? null : d
}

/** Relative time from unix seconds. */
export function relativeTime(unixSec: number | undefined | null): string {
  if (!unixSec) return '—'
  return relativeFromDate(new Date(unixSec * 1000))
}

export function relativeFromDate(date: Date | null | undefined): string {
  if (!date) return '—'
  const diff = Math.max(0, Math.floor((Date.now() - date.getTime()) / 1000))
  if (diff < 60) return '刚刚'
  if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`
  if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`
  return `${Math.floor(diff / 86400)} 天前`
}

/** Compact duration, e.g. 2天 3小时 / 5小时 12分 / 3分 4秒. */
export function formatDuration(totalSec: number | undefined | null): string {
  const sec = Math.max(0, Math.floor(totalSec ?? 0))
  if (sec < 60) return `${sec} 秒`
  if (sec < 3600) {
    const m = Math.floor(sec / 60)
    const s = sec % 60
    return s ? `${m} 分 ${s} 秒` : `${m} 分钟`
  }
  if (sec < 86400) {
    const h = Math.floor(sec / 3600)
    const m = Math.floor((sec % 3600) / 60)
    return m ? `${h} 小时 ${m} 分` : `${h} 小时`
  }
  const d = Math.floor(sec / 86400)
  const h = Math.floor((sec % 86400) / 3600)
  return h ? `${d} 天 ${h} 小时` : `${d} 天`
}

/** Format a lease duration (seconds, 0 = permanent). */
export function formatLease(seconds: number | undefined | null): string {
  if (seconds == null) return '未知'
  if (seconds <= 0) return '永久'
  return formatDuration(seconds)
}

/** Remaining lease: uses lease_remaining when the backend provides it. */
export function formatLeaseRemaining(
  leaseDuration: number | undefined,
  leaseRemaining: number | null | undefined,
  updatedAt: number | undefined,
): string {
  if (leaseRemaining != null && Number.isFinite(leaseRemaining)) {
    return leaseRemaining <= 0 ? '已到期' : `${formatDuration(leaseRemaining)}后到期`
  }
  if (!leaseDuration || leaseDuration <= 0) return '永久'
  if (!updatedAt) return formatLease(leaseDuration)
  const remaining = updatedAt + leaseDuration - Math.floor(Date.now() / 1000)
  if (remaining <= 0) return '已到期'
  return `${formatDuration(remaining)}后到期`
}

export const SCAN_PHASE_LABELS: Record<string, string> = {
  neighbor: '读取邻居表',
  arp: 'ARP 扫描',
  mdns: 'mDNS 查询',
  ssdp: 'SSDP 查询',
  tailscale: 'Tailscale 同步',
  classify: '设备识别',
  done: '完成',
}

/** Ordered scan phases (progress dots); mirrors the backend runScan order. */
export const SCAN_PHASE_ORDER = ['neighbor', 'arp', 'mdns', 'ssdp', 'tailscale', 'classify'] as const

export function scanPhaseLabel(phase: string | undefined): string {
  if (!phase) return '—'
  return SCAN_PHASE_LABELS[phase] ?? phase
}
