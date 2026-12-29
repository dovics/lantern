import {
  Apple,
  Box,
  Brain,
  Cctv,
  Cpu,
  FolderOpen,
  Globe,
  HardDrive,
  MonitorCog,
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
  smb: { label: '文件共享', icon: FolderOpen, color: '#2dd4bf' },
  printer: { label: '打印机', icon: Printer, color: '#fb7185' },
  ssh: { label: 'SSH', icon: Terminal, color: '#a78bfa' },
  rdp: { label: '远程桌面', icon: SquareTerminal, color: '#38bdf8' },
  vnc: { label: 'VNC', icon: MonitorCog, color: '#818cf8' },
  router: { label: '路由器', icon: Router, color: '#67e8f9' },
  media: { label: '媒体', icon: Tv, color: '#f472b6' },
  camera: { label: '摄像头', icon: Cctv, color: '#f97316' },
  iot: { label: 'IoT', icon: Cpu, color: '#fbbf24' },
  apple: { label: 'Apple 服务', icon: Apple, color: '#e2e8f0' },
  airplay: { label: 'AirPlay', icon: Apple, color: '#e2e8f0' },
  plex: { label: 'Plex', icon: Tv, color: '#e5a00d' },
  jellyfin: { label: 'Jellyfin', icon: Tv, color: '#a78bfa' },
  ollama: { label: 'Ollama', icon: Brain, color: '#a3e635' },
  'home-assistant': { label: 'Home Assistant', icon: Cpu, color: '#38bdf8' },
  other: { label: '其他', icon: Box, color: '#94a3b8' },
}

/**
 * Ordered kind filters (matches the backend kind set). New enhanced kinds
 * (smb, vnc, camera, apple, ollama) sit next to their related families; an
 * older backend never emits them, so their pills stay hidden when count is 0.
 */
export const SERVICE_KIND_ORDER: ServiceKind[] = [
  'web',
  'nas',
  'smb',
  'printer',
  'ssh',
  'rdp',
  'vnc',
  'router',
  'media',
  'camera',
  'iot',
  'apple',
  'airplay',
  'plex',
  'jellyfin',
  'ollama',
  'home-assistant',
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

export function fmtMbps(v: number | null | undefined, digits = 2): string {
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

/** True only for URLs the browser can actually open in a new tab. */
export function isHttpUrl(url: string | null | undefined): boolean {
  return typeof url === 'string' && /^https?:\/\//i.test(url.trim())
}

/** Extract host:port from a non-http service URL (e.g. rdp://ip:3389, tcp://ip:22, ssh://ip:22/). */
export function hostPortFromUrl(url: string | null | undefined, fallbackIp?: string, fallbackPort?: number): string {
  if (typeof url === 'string' && url.trim()) {
    try {
      const u = new URL(url.trim())
      const host = u.hostname.replace(/^\[|\]$/g, '')
      const port = u.port || ''
      if (host) return port ? `${host}:${port}` : host
    } catch {
      /* fall through */
    }
  }
  if (fallbackIp) return fallbackPort ? `${fallbackIp}:${fallbackPort}` : fallbackIp
  return ''
}

/** SSH command for ssh services (handles ssh:// URLs and port lists). */
export function sshCommand(ip: string, port?: number, url?: string | null): string {
  let host = ip
  let p = port
  if (typeof url === 'string' && url.trim()) {
    const hp = hostPortFromUrl(url, ip, port)
    const idx = hp.lastIndexOf(':')
    if (idx > 0) {
      host = hp.slice(0, idx)
      const parsed = Number(hp.slice(idx + 1))
      if (Number.isFinite(parsed) && parsed > 0) p = parsed
    } else if (hp) {
      host = hp
    }
  }
  if (!host) return ''
  return p && p !== 22 ? `ssh -p ${p} ${host}` : `ssh ${host}`
}

export interface ServiceAction {
  /** Whether "打开 ↗" (window.open) is usable (http/https only). */
  canOpen: boolean
  /** Secondary copy action (ssh command / rdp target / tcp host:port / raw url). */
  copyLabel?: string
  copyValue?: string
  copyTitle?: string
  /** Explanation shown in the disabled open button's tooltip. */
  hint?: string
}

/** Decides how a service entry can be launched/copied, based on its URL scheme. */
export function serviceAction(s: {
  kind?: string
  url?: string | null
  ip?: string
  ports?: number[]
}): ServiceAction {
  const url = typeof s.url === 'string' ? s.url.trim() : ''
  const port = s.ports?.[0]
  if (url && isHttpUrl(url)) {
    return { canOpen: true }
  }
  const hp = hostPortFromUrl(url || null, s.ip, port)
  switch ((s.kind || '').toLowerCase()) {
    case 'ssh': {
      const cmd = sshCommand(s.ip || '', port, url || null)
      return {
        canOpen: false,
        copyLabel: cmd,
        copyValue: cmd,
        copyTitle: `复制 SSH 命令：${cmd}`,
        hint: 'SSH 服务无法用浏览器打开，已提供复制命令',
      }
    }
    case 'rdp': {
      const target = hostPortFromUrl(url || null, s.ip, port || 3389)
      return {
        canOpen: false,
        copyLabel: target || '复制地址',
        copyValue: target,
        copyTitle: `复制远程桌面地址：${target}（Windows 可用 mstsc /v:${target}）`,
        hint: `远程桌面（RDP）需使用 mstsc：mstsc /v:${target || 'ip:3389'}`,
      }
    }
    case 'nas': {
      // SMB/AFP URLs (smb://ip/) can't be opened in a browser.
      const target = hp || s.ip || ''
      return {
        canOpen: false,
        copyLabel: target,
        copyValue: target,
        copyTitle: `复制共享地址：${url || target}`,
        hint: url
          ? `文件共享协议（${url.split('://')[0]}://）无法用浏览器打开，可复制地址到文件管理器打开`
          : '该服务没有可直接打开的 URL',
      }
    }
    case 'smb': {
      // SMB/CIFS file sharing: smb://ip/ (or smb://ip:port/ when non-default).
      const host = url && /^smb:\/\//i.test(url) ? hostPortFromUrl(url, s.ip, port || 445) : hp || s.ip || ''
      const shareUrl = url && /^smb:\/\//i.test(url) ? url : host ? `smb://${host}/` : ''
      return {
        canOpen: false,
        copyLabel: shareUrl || host || '复制地址',
        copyValue: shareUrl || host,
        copyTitle: `复制共享地址：${shareUrl || host}（Windows 可用 \\\\${host || s.ip}，macOS 访达「前往 → 连接服务器」）`,
        hint: `SMB 文件共享无法用浏览器打开，可复制 smb:// 地址到文件管理器打开`,
      }
    }
    case 'vnc': {
      // VNC remote desktop: vnc://ip:5900 (RealVNC / macOS Screen Sharing / TigerVNC).
      const target = hostPortFromUrl(url || null, s.ip, port || 5900)
      const vncUrl = target ? `vnc://${target}` : ''
      return {
        canOpen: false,
        copyLabel: vncUrl || target || '复制地址',
        copyValue: vncUrl || target,
        copyTitle: `复制 VNC 地址：${vncUrl || target}（VNC Viewer / 远程桌面客户端可打开）`,
        hint: `VNC 远程桌面无法用浏览器打开：${vncUrl || 'vnc://ip:5900'}`,
      }
    }
    case 'camera': {
      // RTSP cameras / NVRs (rtsp://ip:554/...). Keep the URL when present.
      const rtsp = url || (s.ip ? `rtsp://${hostPortFromUrl(null, s.ip, port || 554)}/` : '')
      return {
        canOpen: false,
        copyLabel: rtsp || hp || '复制地址',
        copyValue: rtsp || hp,
        copyTitle: `复制 RTSP 地址：${rtsp || hp}`,
        hint: '摄像头 RTSP 流无法用浏览器打开，可复制地址到 VLC / 监控客户端',
      }
    }
    case 'ollama': {
      // Local LLM server: HTTP API usually openable when url is http://.
      const target = hp || s.ip || ''
      const apiUrl = target ? `http://${target}/` : ''
      return {
        canOpen: false,
        copyLabel: apiUrl || target || '复制地址',
        copyValue: apiUrl || target,
        copyTitle: `复制 Ollama 地址：${apiUrl || target}（API: ${apiUrl || target}api/tags）`,
        hint: 'Ollama 本地大模型服务：浏览器通常无法直接打开页面，可复制地址用于 API 调用',
      }
    }
    case 'apple': {
      // Apple device services (Companion / Sidecar / AirDrop / HomeKit etc.).
      const target = hp || s.ip || ''
      return {
        canOpen: false,
        copyLabel: target || '复制地址',
        copyValue: target,
        copyTitle: `复制设备地址：${target}`,
        hint: 'Apple 设备服务（如 Companion/Sidecar）为局域网私有协议，无法用浏览器打开',
      }
    }
    default: {
      if (url && !/^https?:\/\//i.test(url)) {
        const scheme = url.split('://')[0]
        return {
          canOpen: false,
          copyLabel: hp || url,
          copyValue: hp || url,
          copyTitle: `复制地址：${hp || url}`,
          hint: `${scheme}:// 协议无法用浏览器打开，可复制地址后使用对应客户端`,
        }
      }
      return {
        canOpen: false,
        copyLabel: hp || undefined,
        copyValue: hp || undefined,
        copyTitle: hp ? `复制地址：${hp}` : undefined,
        hint: '该服务没有可直接打开的 URL',
      }
    }
  }
}
