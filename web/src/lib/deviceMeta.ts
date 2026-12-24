import {
  Cpu,
  HardDrive,
  HelpCircle,
  Monitor,
  Printer,
  Router,
  Smartphone,
  type LucideIcon,
} from 'lucide-react'
import type { DeviceType } from '../api/types'

export interface DeviceMeta {
  label: string
  icon: LucideIcon
  /** accent colour (hex) used for glow, pulse ring and icon tint */
  color: string
}

export const DEVICE_META: Record<DeviceType, DeviceMeta> = {
  router: { label: '路由器', icon: Router, color: '#67e8f9' },
  computer: { label: '电脑', icon: Monitor, color: '#60a5fa' },
  phone: { label: '手机', icon: Smartphone, color: '#a78bfa' },
  iot: { label: 'IoT', icon: Cpu, color: '#fbbf24' },
  printer: { label: '打印机', icon: Printer, color: '#fb7185' },
  nas: { label: 'NAS', icon: HardDrive, color: '#34d399' },
  unknown: { label: '未知设备', icon: HelpCircle, color: '#94a3b8' },
}

export function deviceMeta(type: DeviceType | string | undefined): DeviceMeta {
  if (type && type in DEVICE_META) return DEVICE_META[type as DeviceType]
  return DEVICE_META.unknown
}

export function deviceTitle(d: { name?: string; hostname?: string; ip?: string; mac?: string }): string {
  return d.name || d.hostname || d.ip || d.mac || '未知设备'
}

export function formatTime(unixSec: number): string {
  if (!unixSec) return '—'
  const d = new Date(unixSec * 1000)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getMonth() + 1}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

export function relativeTime(unixSec: number): string {
  if (!unixSec) return '—'
  const diff = Math.max(0, Math.floor(Date.now() / 1000) - unixSec)
  if (diff < 60) return '刚刚'
  if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`
  if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`
  return `${Math.floor(diff / 86400)} 天前`
}
