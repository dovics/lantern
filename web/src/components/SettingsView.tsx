import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  Bell,
  CheckCircle2,
  Clock,
  Database,
  Lock,
  Globe,
  Info,
  Network,
  RefreshCw,
  Save,
  Server,
  ShieldAlert,
  ShieldCheck,
  Timer,
  Waypoints,
  Wifi,
  XCircle,
} from 'lucide-react'
import { ApiError, saveSetting } from '../api/client'
import { changePassword } from '../api/ssh'
import type { Capabilities, HealthResponse, ScanStatus, SystemResponse } from '../api/types'
import { queryKeys, useSettingsQuery } from '../hooks/queries'
import {
  formatDateTime,
  parseServerTime,
  relativeFromDate,
} from '../lib/deviceMeta'
import { useToast } from './Toast'

interface SettingsViewProps {
  health: HealthResponse | undefined
  system: SystemResponse | undefined
  scan: ScanStatus | undefined
  healthError: boolean
  systemError: boolean
  demo: boolean
  /** Sign out (clears the session cookie). */
  onLogout?: () => void
}

/** Preference keys persisted via PUT /api/settings/{key}. */
interface PrefDef {
  key: string
  label: string
  description: string
}

const NOTIFY_PREFS: PrefDef[] = [
  {
    key: 'notify.new_device',
    label: '新设备接入告警',
    description: '发现未知 MAC 时弹出 toast 提示（通知中心始终记录）',
  },
  {
    key: 'notify.public_ip',
    label: '公网 IP 变化提醒',
    description: 'UPnP 检测到公网 IP 变化时弹出提示',
  },
  {
    key: 'notify.upnp',
    label: 'UPnP 映射事件',
    description: '映射重建 / 冲突 / 路由器错误等提示',
  },
  {
    key: 'notify.device_status',
    label: '设备上下线提示',
    description: '设备上线 / 离线状态翻转时弹出 toast',
  },
]

/** Summary of the backend's built-in fingerprint port set shown in prose. */
const DEFAULT_FINGERPRINT_PORTS_NOTE = '22、80、443、445、554、3389、5900、8080、9000、11434 等约 60 个常用端口'

/**
 * Validate a fingerprint_ports spec: comma/space/semicolon separated ports
 * (1-65535) and inclusive ranges ("9000-9010"). Mirrors the backend parser
 * (scanner.ParsePortSpec) so saves fail fast with a friendly Chinese message.
 */
export function validatePortSpec(raw: string): { ports: number[]; error?: string } {
  const tokens = raw
    .split(/[,\s;]+/)
    .map((t) => t.trim())
    .filter(Boolean)
  const seen = new Set<number>()
  const bad: string[] = []
  for (const tok of tokens) {
    const range = tok.split(/[-~]/)
    if (range.length === 2) {
      const a = Number(range[0])
      const b = Number(range[1])
      if (!Number.isInteger(a) || !Number.isInteger(b) || a < 1 || b > 65535 || a > b) {
        bad.push(tok)
        continue
      }
      if (b - a + 1 > 1024) {
        return { ports: [], error: `区间 ${tok} 过大（最多 1024 个端口，全端口请用设备上的「全端口扫描」）` }
      }
      for (let p = a; p <= b; p++) seen.add(p)
      continue
    }
    const n = Number(tok)
    if (!Number.isInteger(n) || n < 1 || n > 65535) {
      bad.push(tok)
      continue
    }
    seen.add(n)
  }
  if (bad.length > 0) {
    const shown = bad.slice(0, 3).join('、')
    return { ports: [], error: `无效端口：${shown}${bad.length > 3 ? ` 等 ${bad.length} 项` : ''}（范围 1-65535，区间写法如 9000-9010）` }
  }
  const ports = [...seen].sort((a, b) => a - b)
  if (ports.length > 1024) {
    return { ports: [], error: `端口数量 ${ports.length} 超过上限 1024，请减少后保存` }
  }
  return { ports }
}

function readBool(settings: Record<string, string>, key: string, fallback: boolean): boolean {
  const v = settings[key]
  if (v === undefined) return fallback
  return v === 'true' || v === '1' || v === 'on'
}

const CAP_LABELS: { key: keyof Capabilities; label: string; note: string }[] = [
  { key: 'arp', label: 'ARP 主动扫描', note: 'AF_PACKET 原始套接字，用于 /24 发现与单包解析' },
  { key: 'icmp', label: 'ICMP 探测', note: 'raw ICMP，主探活方式' },
  { key: 'neighbor', label: '邻居表读取', note: 'netlink / /proc/net/arp，被动优先' },
  { key: 'mdns', label: 'mDNS 监听/查询', note: 'UDP 5353 多播，发现主机名与服务' },
  { key: 'ssdp', label: 'SSDP 监听/查询', note: 'UDP 1900 多播，发现 UPnP 设备与网关' },
  { key: 'tcp_probe', label: 'TCP 兜底探测', note: '无需特权，连接常见端口判断在线' },
  { key: 'upnp', label: 'UPnP IGD', note: '路由器端口映射与公网 IP' },
]

function capState(caps: Capabilities | undefined, key: keyof Capabilities): { available?: boolean; reason?: string } {
  if (!caps) return {}
  const entry = caps[key]
  if (entry && typeof entry === 'object' && 'available' in entry) {
    const e = entry as { available: boolean; reason?: string }
    return { available: e.available, reason: e.reason }
  }
  return {}
}

export function SettingsView({ health, system, scan, healthError, systemError, demo, onLogout }: SettingsViewProps) {
  const queryClient = useQueryClient()
  const { data: settings = {}, isError: settingsError } = useSettingsQuery()
  const [savedKey, setSavedKey] = useState<string | null>(null)
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), 15_000)
    return () => window.clearInterval(t)
  }, [])
  void now

  const mutation = useMutation({
    mutationFn: ({ key, value }: { key: string; value: string }) => saveSetting(key, value),
    onSuccess: (_d, vars) => {
      queryClient.setQueryData<Record<string, string>>(queryKeys.settings, (prev) => ({
        ...(prev ?? {}),
        [vars.key]: vars.value,
      }))
      void queryClient.invalidateQueries({ queryKey: queryKeys.settings })
      setSavedKey(vars.key)
      window.setTimeout(() => setSavedKey((k) => (k === vars.key ? null : k)), 1800)
    },
  })

  const caps = system?.capabilities ?? health?.capabilities
  const iface = system?.interface ?? health?.interface
  const scanInfo = scan ?? system?.scan ?? health?.scan
  const degraded = system?.degraded ?? health?.degraded ?? caps?.degraded ?? false
  const version = system?.version ?? health?.version ?? '—'
  const uptimeSec = system?.uptime_sec ?? health?.uptime_sec
  const addr = system?.addr ?? health?.port
  const unreachable = (healthError && systemError) || demo

  const toggle = (def: PrefDef, current: boolean) => {
    if (unreachable) return
    mutation.mutate({ key: def.key, value: current ? 'false' : 'true' })
  }

  // --- 服务指纹端口 (fingerprint_ports): extra quick-scan ports, e.g.
  // "3000,8080,9000-9010". Read from GET /api/settings, saved via PUT.
  const toast = useToast()
  const savedPortsValue = settings['fingerprint_ports'] ?? ''
  const [portsInput, setPortsInput] = useState(savedPortsValue)
  const [portsDirty, setPortsDirty] = useState(false)
  const [portsLoaded, setPortsLoaded] = useState(false)
  useEffect(() => {
    // Adopt server value once it arrives, until the user starts editing.
    if (portsDirty) return
    if (savedPortsValue !== '' || portsLoaded) {
      setPortsInput(savedPortsValue)
      if (savedPortsValue !== '') setPortsLoaded(true)
    }
  }, [savedPortsValue, portsDirty, portsLoaded])
  const portsValidation = validatePortSpec(portsInput)
  const [portsSaving, setPortsSaving] = useState(false)
  const saveFingerprintPorts = async () => {
    if (unreachable || portsValidation.error) return
    setPortsSaving(true)
    try {
      const normalized = portsInput.trim()
      await saveSetting('fingerprint_ports', normalized)
      queryClient.setQueryData<Record<string, string>>(queryKeys.settings, (prev) => ({
        ...(prev ?? {}),
        fingerprint_ports: normalized,
      }))
      setPortsInput(normalized)
      setPortsDirty(false)
      setPortsLoaded(true)
      setSavedKey('fingerprint_ports')
      window.setTimeout(() => setSavedKey((k) => (k === 'fingerprint_ports' ? null : k)), 1800)
      void queryClient.invalidateQueries({ queryKey: queryKeys.settings })
      toast.push(
        normalized
          ? `已保存服务指纹端口（追加 ${portsValidation.ports.length} 个端口），下次重扫生效`
          : '已清空服务指纹端口（仅使用默认端口），下次重扫生效',
        'success',
      )
    } catch (err) {
      toast.push(`保存服务指纹端口失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
    } finally {
      setPortsSaving(false)
    }
  }

  return (
    <div className="h-full overflow-auto">
      <div className="mx-auto flex max-w-[920px] flex-col gap-4 pb-6">
        {/* Run status */}
        <div className="glass rounded-2xl p-5">
          <div className="mb-4 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
            <Server size={16} className="text-cyan-300" />
            运行状态
          </div>
          <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
            <InfoTile
              icon={Wifi}
              label="后端状态"
              value={unreachable ? '不可达 / 演示' : degraded ? '降级' : '正常'}
              tone={unreachable || degraded ? 'warn' : 'ok'}
            />
            <InfoTile icon={Database} label="SQLite" value={health?.db ?? '—'} tone={health?.db === 'ok' ? 'ok' : 'warn'} />
            <InfoTile icon={Info} label="版本" value={version} />
            <InfoTile icon={Clock} label="运行时长" value={uptimeSec != null ? formatUptime(uptimeSec) : '—'} />
            <InfoTile icon={Globe} label="监听地址" value={addr || '—'} />
            <InfoTile icon={Activity} label="SSE 订阅者" value={String(health?.subscribers ?? system?.subscribers ?? '—')} />
            <InfoTile
              icon={Network}
              label="设备 / 在线"
              value={`${system?.device_count ?? '—'} / ${system?.online_count ?? '—'}`}
            />
            <InfoTile icon={Timer} label="探活间隔" value={scanInfo?.probe_interval_sec ? `${scanInfo.probe_interval_sec}s` : '—'} />
          </div>
        </div>

        {/* Interface */}
        <div className="glass rounded-2xl p-5">
          <div className="mb-1 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
            <Network size={16} className="text-cyan-300" />
            监听网卡
          </div>
          <p className="mb-4 text-[11.5px] text-slate-500">
            后端自动识别默认路由所在网卡（可用 <span className="font-mono text-slate-400">LANTERN_IFACE</span> /{' '}
            <span className="font-mono text-slate-400">LANTERN_SUBNET</span> 覆盖）。
          </p>
          {iface ? (
            <div className="grid grid-cols-2 gap-3 md:grid-cols-3">
              <KeyVal label="接口" value={iface.name || '—'} mono />
              <KeyVal label="IP 地址" value={iface.ip || '—'} mono />
              <KeyVal label="子网" value={iface.subnet || '—'} mono />
              <KeyVal label="网关" value={iface.gateway || '—'} mono />
              <KeyVal label="广播地址" value={iface.broadcast || '—'} mono />
              <KeyVal label="接口 MAC" value={iface.mac || '—'} mono />
            </div>
          ) : (
            <div className="text-[12px] text-slate-500">无法获取网卡信息（后端不可达或 monitor 未启动）。</div>
          )}
        </div>

        {/* Probe / scan facts (read-only) */}
        <div className="glass rounded-2xl p-5">
          <div className="mb-1 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
            <Timer size={16} className="text-cyan-300" />
            扫描与探活
          </div>
          <p className="mb-4 text-[11.5px] text-slate-500">
            探活周期、扫描窗口与定时全量扫描周期由后端环境变量（<span className="font-mono text-slate-400">LANTERN_PROBE_INTERVAL</span> /{' '}
            <span className="font-mono text-slate-400">LANTERN_SCAN_INTERVAL</span> 等）在启动时决定，页面只读展示后台实际生效值，不支持热修改。
          </p>
          <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
            <KeyVal label="探活间隔（后台实际值）" value={scanInfo?.probe_interval_sec ? `${scanInfo.probe_interval_sec} 秒` : '—'} mono />
            <KeyVal
              label="下次探活"
              value={
                scanInfo?.next_probe_at
                  ? `${parseServerTime(scanInfo.next_probe_at)?.toLocaleTimeString('zh-CN', { hour12: false }) ?? '—'}（${relativeFromDate(parseServerTime(scanInfo.next_probe_at))}）`
                  : '—'
              }
            />
            <KeyVal
              label="上次扫描"
              value={scanInfo?.last_scan_at ? relativeFromDate(parseServerTime(scanInfo.last_scan_at)) : '尚未扫描'}
              title={scanInfo?.last_scan_at ? formatDateTime(parseServerTime(scanInfo.last_scan_at)!.getTime() / 1000) : undefined}
            />
            <KeyVal
              label="上次结果"
              value={
                scanInfo?.last_scan_at
                  ? `发现 ${scanInfo.last_found} · 新 ${scanInfo.last_new}${scanInfo.last_duration_ms ? ` · ${(scanInfo.last_duration_ms / 1000).toFixed(1)}s` : ''}`
                  : '—'
              }
            />
            <KeyVal
              label="定时全量扫描"
              value={
                scanInfo?.scan_interval_sec
                  ? `每 ${formatInterval(scanInfo.scan_interval_sec)}`
                  : scanInfo?.scan_interval_sec === 0
                    ? '已关闭'
                    : '—'
              }
              mono
            />
            <KeyVal
              label="快速探活（刚离线设备）"
              value={
                scanInfo?.fast_probe_enabled
                  ? `每 ${formatInterval(scanInfo.fast_probe_interval_sec ?? 0)} · 窗口 ${formatInterval(scanInfo.recent_offline_window_sec ?? 0)}`
                  : scanInfo?.fast_probe_enabled === false
                    ? '已关闭'
                    : '—'
              }
              mono
            />
            <KeyVal
              label="下次定时扫描"
              value={
                scanInfo?.next_scan_at
                  ? `${parseServerTime(scanInfo.next_scan_at)?.toLocaleTimeString('zh-CN', { hour12: false }) ?? '—'}（${relativeFromDate(parseServerTime(scanInfo.next_scan_at))}）`
                  : '—'
              }
            />
          </div>
          {scanInfo?.last_error && (
            <div className="mt-3 rounded-xl border border-rose-400/25 bg-rose-500/10 px-3 py-2 text-[11.5px] text-rose-200">
              上次扫描错误：{scanInfo.last_error}
            </div>
          )}
        </div>

        {/* 服务指纹端口 (fingerprint_ports): extra quick-scan ports */}
        <div className="glass rounded-2xl p-5" data-testid="settings-fingerprint-ports">
          <div className="mb-1 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
            <Network size={16} className="text-cyan-300" />
            服务指纹端口
            <span className="rounded-full bg-cyan-400/12 px-2 py-0.5 text-[10.5px] font-normal text-cyan-200">
              追加端口
            </span>
          </div>
          <p className="mb-3 text-[11.5px] leading-relaxed text-slate-500">
            在默认指纹端口（{DEFAULT_FINGERPRINT_PORTS_NOTE}）之外，为服务目录的快速重扫与设备指纹
            <span className="text-slate-400">追加</span>要探测的 TCP 端口。支持逗号 / 空格分隔的端口或区间，例如{' '}
            <span className="font-mono text-slate-400">3000,8080,9000-9010</span>（最多 1024 个）。留空则只使用默认端口。
            保存后对下次「重新扫描服务」或全端口扫描生效，无需重启；环境变量{' '}
            <span className="font-mono text-slate-400">LANTERN_FINGERPRINT_PORTS</span> 也会被合并。
          </p>
          <label className="block text-[11px] font-medium text-slate-400" htmlFor="settings-fingerprint-ports-input">
            追加端口（逗号分隔端口或范围）
          </label>
          <textarea
            id="settings-fingerprint-ports-input"
            value={portsInput}
            rows={2}
            spellCheck={false}
            disabled={unreachable || portsSaving}
            onChange={(e) => {
              setPortsInput(e.target.value)
              setPortsDirty(true)
            }}
            placeholder="例如：3000,8080,9000-9010"
            data-testid="settings-fingerprint-ports-input"
            className="mt-1.5 w-full resize-y rounded-xl border border-white/12 bg-white/[0.04] px-3 py-2 font-mono text-[12.5px] text-slate-100 placeholder:text-slate-600 focus:border-cyan-300/45 focus:outline-none disabled:opacity-55"
          />
          <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-[10.5px]">
            {portsValidation.error ? (
              <span className="text-rose-300" data-testid="settings-fingerprint-ports-error">
                {portsValidation.error}
              </span>
            ) : (
              <span className="text-slate-500" data-testid="settings-fingerprint-ports-hint">
                {portsValidation.ports.length > 0
                  ? `解析到 ${portsValidation.ports.length} 个端口（与默认端口合并、去重后排序）`
                  : '未追加额外端口'}
              </span>
            )}
            {savedKey === 'fingerprint_ports' && (
              <span className="flex items-center gap-0.5 text-emerald-300">
                <CheckCircle2 size={11} /> 已保存
              </span>
            )}
          </div>
          <div className="mt-3 flex flex-wrap items-center justify-end gap-2">
            <button
              type="button"
              onClick={() => {
                setPortsInput(savedPortsValue)
                setPortsDirty(false)
              }}
              disabled={unreachable || portsSaving || !portsDirty}
              data-testid="settings-fingerprint-ports-reset"
              className="rounded-xl px-3 py-1.5 text-[11.5px] text-slate-400 transition-colors hover:bg-white/[0.06] hover:text-slate-200 disabled:cursor-not-allowed disabled:opacity-40"
            >
              还原
            </button>
            <button
              type="button"
              onClick={() => void saveFingerprintPorts()}
              disabled={unreachable || portsSaving || Boolean(portsValidation.error) || (!portsDirty && portsInput === savedPortsValue)}
              data-testid="settings-fingerprint-ports-save"
              className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-3.5 py-1.5 text-[12px] font-semibold text-slate-950 transition-opacity hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-45"
            >
              <Save size={12} /> {portsSaving ? '保存中…' : '保存端口设置'}
            </button>
          </div>
          {unreachable && (
            <div className="mt-3 rounded-xl border border-amber-300/25 bg-amber-400/10 px-3 py-2 text-[11.5px] text-amber-200">
              {demo ? '演示模式：后端不可达，服务指纹端口无法读写。' : '后端不可达，服务指纹端口暂不可修改。'}
            </div>
          )}
        </div>

        {/* Notification prefs persisted to /api/settings */}
        <div className="glass rounded-2xl p-5">
          <div className="mb-1 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
            <Bell size={16} className="text-cyan-300" />
            通知偏好
          </div>
          <p className="mb-4 text-[11.5px] text-slate-500">
            以下开关真实读写后端 <span className="font-mono text-slate-400">/api/settings/{'{key}'}</span>（SQLite settings 表持久化）；关闭后前端不再弹出该类 toast 提示，通知中心仍会记录全部事件。
            {settingsError && <span className="ml-1 text-amber-300">· 设置读取失败（后端不可达）</span>}
          </p>
          <div className="flex flex-col gap-2.5">
            {NOTIFY_PREFS.map((def) => {
              const value = readBool(settings, def.key, true)
              const busy = mutation.isPending && mutation.variables?.key === def.key
              return (
                <div
                  key={def.key}
                  className="flex items-center justify-between gap-4 rounded-xl border border-white/8 bg-white/[0.03] px-4 py-3"
                >
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 text-[12.5px] text-slate-200">
                      {def.label}
                      <span className="hidden font-mono text-[10px] text-slate-600 sm:inline">{def.key}</span>
                      {savedKey === def.key && (
                        <span className="flex items-center gap-0.5 text-[10.5px] text-emerald-300">
                          <CheckCircle2 size={11} /> 已保存
                        </span>
                      )}
                    </div>
                    <div className="text-[11px] text-slate-500">{def.description}</div>
                  </div>
                  <button
                    type="button"
                    role="switch"
                    aria-checked={value}
                    aria-label={def.label}
                    disabled={unreachable || busy}
                    onClick={() => toggle(def, value)}
                    className={[
                      'relative h-6 w-11 shrink-0 rounded-full transition-colors disabled:cursor-not-allowed disabled:opacity-45',
                      value ? 'bg-cyan-400/80' : 'bg-white/12',
                    ].join(' ')}
                  >
                    <span
                      className={[
                        'absolute top-0.5 h-5 w-5 rounded-full bg-slate-950 shadow transition-transform',
                        value ? 'translate-x-[22px]' : 'translate-x-0.5',
                      ].join(' ')}
                    />
                  </button>
                </div>
              )
            })}
          </div>
          {unreachable && (
            <div className="mt-3 rounded-xl border border-amber-300/25 bg-amber-400/10 px-3 py-2 text-[11.5px] text-amber-200">
              {demo ? '演示模式：后端不可达，通知偏好无法读写。' : '后端不可达，通知偏好暂不可修改。'}
            </div>
          )}
        </div>

        {/* Public IP monitoring explanation */}
        <div className="glass rounded-2xl p-5">
          <div className="mb-1 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
            <Globe size={16} className="text-cyan-300" />
            公网 IP 监控
          </div>
          <p className="mb-4 text-[11.5px] text-slate-500">
            公网 IP 由 UPnP 模块通过路由器 IGD 读取（<span className="font-mono text-slate-400">/api/system</span> 的{' '}
            <span className="font-mono text-slate-400">network.public_ip</span>）。检测到变化时后端写入通知中心并推送 SSE{' '}
            <span className="font-mono text-slate-400">public_ip</span> 事件；是否弹出 toast 由上方「公网 IP 变化提醒」控制。DDNS 自动更新未在本阶段实现。
          </p>
          <div className="grid grid-cols-2 gap-3 md:grid-cols-3">
            <KeyVal label="当前公网 IP" value={system?.network?.public_ip || system?.public_ip || '未知'} mono />
            <KeyVal
              label="本次 IP 起始"
              value={
                system?.network?.public_ip_since
                  ? `${relativeFromDate(new Date(system.network.public_ip_since * 1000))}变更`
                  : '—'
              }
              title={
                system?.network?.public_ip_since
                  ? formatDateTime(system.network.public_ip_since)
                  : undefined
              }
            />
            <KeyVal
              label="UPnP 状态"
              value={
                caps?.upnp?.available
                  ? '可用'
                  : caps?.upnp?.reason
                    ? `不可用（${caps.upnp.reason}）`
                    : '未知'
              }
              tone={caps?.upnp?.available ? 'ok' : 'warn'}
            />
          </div>
        </div>

        {/* Capability self-check */}
        <div className="glass rounded-2xl p-5">
          <div className="mb-1 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
            {degraded ? (
              <ShieldAlert size={16} className="text-amber-300" />
            ) : (
              <ShieldCheck size={16} className="text-emerald-300" />
            )}
            能力自检
            <span
              className={[
                'ml-1 rounded-full px-2 py-0.5 text-[10.5px]',
                degraded ? 'bg-amber-400/15 text-amber-200' : 'bg-emerald-400/15 text-emerald-300',
              ].join(' ')}
            >
              {degraded ? '降级运行' : '全部核心能力正常'}
            </span>
          </div>
          <p className="mb-4 text-[11.5px] text-slate-500">启动时逐项自检的结果（/api/health capabilities），不发探测包。原始套接字可用：{caps?.raw_sockets ? '是' : '否'}。</p>
          {caps ? (
            <div className="flex flex-col gap-1.5">
              {CAP_LABELS.map((c) => {
                const st = capState(caps, c.key)
                const ok = st.available === true
                return (
                  <div
                    key={String(c.key)}
                    className="flex items-start gap-3 rounded-xl border border-white/8 bg-white/[0.03] px-3.5 py-2.5"
                  >
                    {ok ? (
                      <CheckCircle2 size={15} className="mt-0.5 shrink-0 text-emerald-300" />
                    ) : (
                      <XCircle size={15} className="mt-0.5 shrink-0 text-amber-300" />
                    )}
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2 text-[12.5px] text-slate-200">
                        {c.label}
                        <span className="font-mono text-[10px] text-slate-600">{String(c.key)}</span>
                        <span className={`ml-auto text-[10.5px] ${ok ? 'text-emerald-300' : 'text-amber-300'}`}>
                          {ok ? '可用' : '不可用'}
                        </span>
                      </div>
                      <div className="text-[11px] text-slate-500">
                        {c.note}
                        {!ok && st.reason ? <span className="text-amber-200/80"> · 原因：{st.reason}</span> : null}
                      </div>
                    </div>
                  </div>
                )
              })}
              {/* Tailscale (optional enhancement; unavailable never degrades core capabilities) */}
              {(() => {
                const tsCap = caps?.tailscale
                const ts = system?.tailscale
                if (!tsCap && !ts) return null
                const ok = ts ? ts.available !== false : tsCap?.available === true
                const nodes = ts?.peer_count ?? tsCap?.node_count
                const online = ts?.online_count
                const tailnet = ts?.tailnet || ts?.magic_dns_suffix || tsCap?.tailnet
                const reason = ts?.reason || ts?.error || tsCap?.reason
                const lastSync = parseServerTime(ts?.last_sync_at)
                return (
                  <div
                    className="flex items-start gap-3 rounded-xl border border-teal-300/15 bg-teal-400/[0.04] px-3.5 py-2.5"
                    data-testid="settings-tailscale"
                  >
                    {ok ? (
                      <CheckCircle2 size={15} className="mt-0.5 shrink-0 text-teal-300" />
                    ) : (
                      <XCircle size={15} className="mt-0.5 shrink-0 text-slate-400" />
                    )}
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2 text-[12.5px] text-slate-200">
                        <Waypoints size={13} className={ok ? 'text-teal-300' : 'text-slate-500'} />
                        Tailscale 节点发现
                        <span className="font-mono text-[10px] text-slate-600">tailscale</span>
                        <span className={`ml-auto text-[10.5px] ${ok ? 'text-teal-300' : 'text-slate-400'}`}>
                          {ok ? '可用' : '不可用'}
                        </span>
                      </div>
                      <div className="text-[11px] leading-relaxed text-slate-500">
                        只读尾网节点发现（本地 LocalAPI，可选增强，不影响局域网发现与降级判定）。
                        {nodes != null && (
                          <span className="text-slate-400">
                            {' '}· 节点 {nodes}
                            {online != null ? `（${online} 在线）` : ''}
                          </span>
                        )}
                        {tailnet && <span className="font-mono text-slate-400"> · tailnet {tailnet}</span>}
                        {ok && ts?.self_ip && (
                          <span className="font-mono text-slate-400">
                            {' '}· 本机 {ts.self_ip}
                            {ts.backend_state ? ` (${ts.backend_state})` : ''}
                          </span>
                        )}
                        {ok && lastSync && <span className="text-slate-400"> · 上次同步 {relativeFromDate(lastSync)}</span>}
                        {!ok && reason && <span className="text-slate-400"> · 原因：{reason}</span>}
                      </div>
                    </div>
                  </div>
                )
              })()}
            </div>
          ) : (
            <>
            <div className="text-[12px] text-slate-500">无法获取能力自检结果（后端不可达）。</div>
            {(() => {
              const ts = system?.tailscale
              if (!ts) return null
              return (
                <div
                  className="mt-2 flex items-start gap-3 rounded-xl border border-teal-300/15 bg-teal-400/[0.04] px-3.5 py-2.5"
                  data-testid="settings-tailscale"
                >
                  <Waypoints size={14} className={ts.available !== false ? 'mt-0.5 shrink-0 text-teal-300' : 'mt-0.5 shrink-0 text-slate-500'} />
                  <div className="min-w-0 flex-1 text-[11.5px] text-slate-400">
                    Tailscale 节点发现：{ts.available !== false ? `可用 · ${ts.peer_count ?? 0} 节点${ts.online_count != null ? `（${ts.online_count} 在线）` : ''}` : `不可用${ts.reason ? `（${ts.reason}）` : ''}`}
                  </div>
                </div>
              )
            })()}
            </>
          )}
          {caps?.reasons && caps.reasons.length > 0 && (
            <div className="mt-3 rounded-xl border border-amber-300/20 bg-amber-400/8 px-3.5 py-2.5 text-[11.5px] text-amber-100">
              <div className="mb-1 font-medium">后端降级原因列表</div>
              <ul className="list-inside list-disc space-y-0.5 font-mono text-[11px] text-amber-200/90">
                {caps.reasons.map((r, i) => (
                  <li key={i} className="break-all">
                    {r}
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>

        {/* Account / admin password */}
        <AccountCard onLogout={onLogout} />

        {/* About */}
        <div className="glass rounded-2xl p-5 text-[11.5px] leading-relaxed text-slate-500">
          <div className="mb-1 flex items-center gap-2 text-[12.5px] font-medium text-slate-300">
            <Save size={13} className="text-cyan-300" />
            关于 LANtern
          </div>
          家庭局域网感知与网络健康工具 · Go 单二进制 + 内嵌 React 前端 + SQLite · 版本 {version}。
          通知走站内通知中心（SSE），不接入 Slack / 邮件。扫描状态每 1.5 秒轮询（扫描中）刷新。
          <RefreshCw size={11} className="ml-1 inline" />
          <div className="mt-2 border-t border-white/5 pt-2 text-[11px] text-slate-500">
            设备识别依赖 mDNS / SSDP / 反向 DNS / 常见端口指纹，可能误判，可在设备上右键（或列表「类型」下拉）手动改类型并固定。
          </div>
        </div>
      </div>
    </div>
  )
}

function AccountCard({ onLogout }: { onLogout?: () => void }) {
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [confirm, setConfirm] = useState('')
  const [busy, setBusy] = useState(false)
  const [msg, setMsg] = useState<{ kind: 'ok' | 'err'; text: string } | null>(null)

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    setMsg(null)
    if (next.length < 8) {
      setMsg({ kind: 'err', text: '新密码至少 8 位' })
      return
    }
    if (next !== confirm) {
      setMsg({ kind: 'err', text: '两次输入的新密码不一致' })
      return
    }
    setBusy(true)
    try {
      const res = await changePassword(current, next)
      setMsg({ kind: 'ok', text: `密码已修改，已重新加密 ${res.reencrypted} 条已保存的 SSH 凭据，其他会话已失效` })
      setCurrent('')
      setNext('')
      setConfirm('')
    } catch (err) {
      if (err instanceof ApiError && err.status === 423) {
        setMsg({ kind: 'err', text: '凭据库已锁定，请先重新登录解锁' })
      } else {
        setMsg({ kind: 'err', text: err instanceof Error ? err.message : '修改密码失败' })
      }
    } finally {
      setBusy(false)
    }
  }

  const inputCls =
    'w-full rounded-xl border border-white/10 bg-white/[0.04] px-3 py-2 text-[12.5px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-cyan-300/50'

  return (
    <div className="glass rounded-2xl p-5" data-testid="settings-account">
      <div className="mb-1 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
        <Lock size={15} className="text-cyan-300" />
        管理员账号与 SSH 凭据加密
      </div>
      <p className="mb-4 text-[11.5px] leading-relaxed text-slate-500">
        登录密码同时用于派生 SSH 凭据的加密密钥（AES-256-GCM）。修改密码会用新密钥重新加密所有已保存的 SSH 密码/私钥，并吊销其他登录会话。
        LANtern 使用明文 HTTP，密码在局域网内传输不加密，建议仅在可信局域网 / Tailscale 内使用。
      </p>
      <form onSubmit={(e) => void submit(e)} className="grid gap-2.5 sm:grid-cols-3">
        <input
          type="password"
          autoComplete="current-password"
          placeholder="当前密码"
          value={current}
          onChange={(e) => setCurrent(e.target.value)}
          className={inputCls}
          data-testid="settings-pw-current"
        />
        <input
          type="password"
          autoComplete="new-password"
          placeholder="新密码（至少 8 位）"
          value={next}
          onChange={(e) => setNext(e.target.value)}
          className={inputCls}
          data-testid="settings-pw-new"
        />
        <input
          type="password"
          autoComplete="new-password"
          placeholder="再次输入新密码"
          value={confirm}
          onChange={(e) => setConfirm(e.target.value)}
          className={inputCls}
          data-testid="settings-pw-confirm"
        />
        <div className="flex flex-wrap items-center gap-2 sm:col-span-3">
          <button
            type="submit"
            disabled={busy || !current || !next}
            data-testid="settings-pw-submit"
            className="rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-3.5 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-40"
          >
            {busy ? '修改中…' : '修改密码'}
          </button>
          {onLogout && (
            <button
              type="button"
              onClick={onLogout}
              data-testid="settings-logout"
              className="rounded-xl border border-rose-300/25 bg-rose-500/8 px-3.5 py-1.5 text-[12px] text-rose-200 hover:bg-rose-500/15"
            >
              登出
            </button>
          )}
          {msg && (
            <span
              className={`text-[11.5px] ${msg.kind === 'ok' ? 'text-emerald-300' : 'text-rose-300'}`}
              data-testid="settings-pw-msg"
            >
              {msg.text}
            </span>
          )}
        </div>
      </form>
    </div>
  )
}

function formatInterval(sec: number): string {
  if (sec >= 3600) return sec % 3600 === 0 ? `${sec / 3600} 小时` : `${(sec / 3600).toFixed(1)} 小时`
  if (sec >= 60) return sec % 60 === 0 ? `${sec / 60} 分钟` : `${(sec / 60).toFixed(1)} 分钟`
  return `${sec} 秒`
}

function KeyVal({
  label,
  value,
  mono,
  tone,
  title,
}: {
  label: string
  value: string
  mono?: boolean
  tone?: 'ok' | 'warn'
  title?: string
}) {
  return (
    <div className="rounded-xl border border-white/8 bg-white/[0.03] px-3.5 py-2.5" title={title}>
      <div className="text-[10px] tracking-wider text-slate-500 uppercase">{label}</div>
      <div
        className={[
          'mt-1 truncate text-[12.5px] font-medium',
          mono ? 'font-mono' : '',
          tone === 'ok' ? 'text-emerald-300' : tone === 'warn' ? 'text-amber-300' : 'text-slate-200',
        ].join(' ')}
      >
        {value}
      </div>
    </div>
  )
}

function InfoTile({
  icon: Icon,
  label,
  value,
  tone,
}: {
  icon: typeof Wifi
  label: string
  value: string
  tone?: 'ok' | 'warn'
}) {
  return (
    <div className="rounded-xl border border-white/8 bg-white/[0.03] px-3.5 py-3">
      <div className="flex items-center gap-1.5 text-[10px] tracking-wider text-slate-500 uppercase">
        <Icon size={11} />
        {label}
      </div>
      <div
        className={[
          'mt-1.5 truncate font-mono text-[13px] font-medium',
          tone === 'ok' ? 'text-emerald-300' : tone === 'warn' ? 'text-amber-300' : 'text-slate-200',
        ].join(' ')}
      >
        {value}
      </div>
    </div>
  )
}

function formatUptime(sec: number): string {
  if (sec < 60) return `${sec}s`
  if (sec < 3600) return `${Math.floor(sec / 60)}m ${sec % 60}s`
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  if (h < 24) return `${h}h ${m}m`
  const d = Math.floor(h / 24)
  return `${d}d ${h % 24}h`
}
