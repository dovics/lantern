import { useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  Info,
  Lightbulb,
  Monitor,
  Server,
  ShieldAlert,
  Waypoints,
  XCircle,
} from 'lucide-react'
import { ApiError, createPortMapping } from '../api/client'
import type {
  Device,
  PortMapping,
  PortMappingCreateInput,
  PortMappingErrorBody,
  RouterStatus,
} from '../api/types'
import { queryKeys } from '../hooks/queries'
import { deviceTitle, isTailnet } from '../lib/deviceMeta'

interface PortMappingCreateFormProps {
  devices: Device[]
  router?: RouterStatus
  /** LAN interface IP from /api/system (fallback when router.local_ip is absent). */
  interfaceIp?: string
  prefillDevice: Device | null
  onToast: (message: string, kind?: 'info' | 'success' | 'warn') => void
}

type ConflictState = { kind: 'conflict'; existing?: PortMapping; message: string } | null
type TargetReject = { message: string; allowed?: string[] } | null

/** Backend validation limit: lease_duration max 604800 s (7 days); 0 = permanent. */
const MAX_LEASE_SECONDS = 604800

const LEASE_PRESETS: { value: string; label: string }[] = [
  { value: '0', label: '永久（推荐）' },
  { value: '60', label: '60 秒（1 分钟）' },
  { value: '120', label: '120 秒（2 分钟）' },
  { value: '600', label: '600 秒（10 分钟）' },
  { value: '7200', label: '7200 秒（2 小时）' },
  { value: '86400', label: '86400 秒（1 天）' },
  { value: 'custom', label: '自定义…' },
]

interface ServicePreset {
  id: string
  label: string
  /** internal port on the host; 0 = custom entry */
  port: number
  protocol: 'TCP' | 'UDP'
}

/** Common services running on the LANtern host (x99). */
const SERVICE_PRESETS: ServicePreset[] = [
  { id: 'ssh', label: 'SSH', port: 22, protocol: 'TCP' },
  { id: 'lantern', label: 'LANtern 面板', port: 18080, protocol: 'TCP' },
  { id: 'traefik-http', label: 'Traefik HTTP', port: 80, protocol: 'TCP' },
  { id: 'traefik-https', label: 'Traefik HTTPS', port: 443, protocol: 'TCP' },
  { id: 'totoro', label: 'totoro-panel', port: 2080, protocol: 'TCP' },
  { id: 'rdp', label: 'RDP 远程桌面', port: 3389, protocol: 'TCP' },
  { id: 'ollama', label: 'Ollama', port: 11434, protocol: 'TCP' },
  { id: 'custom', label: '自定义…', port: 0, protocol: 'TCP' },
]

function apiErrorCode(err: unknown): string | undefined {
  if (!(err instanceof ApiError)) return undefined
  const body = err.body as { code?: unknown } | undefined
  return body && typeof body.code === 'string' ? body.code : undefined
}

function apiErrorDetail(err: ApiError): string {
  const body = err.body as { detail?: unknown } | undefined
  return body && typeof body.detail === 'string' && body.detail ? `${err.message}（${body.detail}）` : err.message
}

function isTableFullError(err: unknown): boolean {
  if (!(err instanceof ApiError) || err.status !== 409) return false
  const code = apiErrorCode(err)
  if (code === 'table_full') return true
  if (code) return false
  const msg = err.message.toLowerCase()
  return msg.includes('满') || msg.includes('full') || msg.includes('capacity') || msg.includes('limit')
}

function isConflictError(err: unknown): boolean {
  if (!(err instanceof ApiError) || err.status !== 409) return false
  const code = apiErrorCode(err)
  if (code === 'conflict') return true
  if (code) return false
  return !isTableFullError(err)
}

function isExternal(m: PortMapping): boolean {
  if (typeof m.owned === 'boolean') return !m.owned
  return !(m.source === 'lantern' || m.source === 'manual')
}

export function PortMappingCreateForm({
  devices,
  router,
  interfaceIp,
  prefillDevice,
  onToast,
}: PortMappingCreateFormProps) {
  const queryClient = useQueryClient()

  // Local host addresses: router.local_ip / local_ips, fallback interface.ip.
  const localIps = useMemo(() => {
    const set = new Set<string>()
    for (const ip of router?.local_ips ?? []) if (ip) set.add(ip)
    if (router?.local_ip) set.add(router.local_ip)
    if (interfaceIp) set.add(interfaceIp)
    return [...set]
  }, [router?.local_ip, router?.local_ips, interfaceIp])
  const localIp = router?.local_ip || localIps[0] || ''
  // The ONT only accepts mappings targeting the host itself. Backend flag is
  // authoritative; when absent, fall back to "local IP known ⇒ restrict".
  const onlyLocal =
    router?.only_local_targets === true || (router?.only_local_targets === undefined && Boolean(localIp))

  const lanDevices = useMemo(() => devices.filter((d) => !isTailnet(d) && !d.is_gateway), [devices])
  const tailnetCount = useMemo(() => devices.filter((d) => isTailnet(d)).length, [devices])
  const isLocalIp = (ip: string) => localIps.includes(ip)

  // --- form state ---
  const [protocol, setProtocol] = useState<'TCP' | 'UDP'>('TCP')
  const [targetKey, setTargetKey] = useState<string>(() =>
    prefillDevice && !isTailnet(prefillDevice) ? `d:${prefillDevice.id}` : 'local',
  )
  const [presetId, setPresetId] = useState<string>('custom')
  const [internalPort, setInternalPort] = useState('')
  const [externalPort, setExternalPort] = useState('')
  const [syncPorts, setSyncPorts] = useState(true)
  const [name, setName] = useState(prefillDevice ? `${deviceTitle(prefillDevice)} 映射` : '')
  const [leaseChoice, setLeaseChoice] = useState('0')
  const [customLease, setCustomLease] = useState('')
  const [conflict, setConflict] = useState<ConflictState>(null)
  const [formError, setFormError] = useState<string | null>(null)
  const [targetReject, setTargetReject] = useState<TargetReject>(null)
  const [helpOpen, setHelpOpen] = useState(true)
  const nameTouched = useRef(false)

  // Re-apply prefill if the parent swaps the target while mounted.
  useEffect(() => {
    if (!prefillDevice) return
    if (isTailnet(prefillDevice)) {
      setTargetKey('local')
      setTargetReject(null)
      return
    }
    setTargetKey(`d:${prefillDevice.id}`)
    if (!nameTouched.current) setName(`${deviceTitle(prefillDevice)} 映射`)
    setTargetReject(null)
  }, [prefillDevice])

  // --- resolve target ---
  const targetDevice =
    targetKey.startsWith('d:') ? devices.find((d) => d.id === Number(targetKey.slice(2))) : undefined
  const targetIp = targetKey === 'local' ? localIp : targetDevice?.ip || ''
  const targetIsLocal = targetKey === 'local' || (Boolean(targetIp) && isLocalIp(targetIp))
  const targetNonLocal = targetKey !== 'local' && !targetIsLocal
  const targetBlocked = targetNonLocal && onlyLocal
  const linkedDevice =
    targetKey === 'local'
      ? lanDevices.find((d) => d.ip && isLocalIp(d.ip))
      : targetDevice
  const targetLabel = targetKey === 'local' ? '本机' : targetDevice ? deviceTitle(targetDevice) : '未知目标'
  const prefillTailnet = Boolean(prefillDevice && isTailnet(prefillDevice))

  // --- port linkage: external mirrors internal until the user edits external ---
  const effectiveExternalPort = syncPorts ? internalPort : externalPort
  const changeInternalPort = (v: string) => setInternalPort(v)
  const toggleSync = (next: boolean) => {
    if (!next) setExternalPort(internalPort)
    setSyncPorts(next)
  }
  const pickPreset = (id: string) => {
    setPresetId(id)
    const p = SERVICE_PRESETS.find((x) => x.id === id)
    if (p && p.port > 0) {
      setInternalPort(String(p.port))
      setProtocol(p.protocol)
      if (!syncPorts) setExternalPort(String(p.port))
      if (!nameTouched.current) setName(`${p.label} 映射`)
    }
  }

  const leaseSeconds = useMemo(() => {
    if (leaseChoice === 'custom') {
      const n = Number(customLease)
      return Number.isFinite(n) && n > 0 ? Math.floor(n) : 0
    }
    return Number(leaseChoice) || 0
  }, [leaseChoice, customLease])

  const leaseError = leaseSeconds > MAX_LEASE_SECONDS
    ? `租约最长 ${MAX_LEASE_SECONDS} 秒（7 天）；0 表示永久`
    : leaseChoice === 'custom' && customLease !== '' && Number(customLease) === 0
      ? '自定义租约必须大于 0；需要永久请选择「永久」'
      : null

  const portError =
    internalPort !== '' && (Number(internalPort) < 1 || Number(internalPort) > 65535)
      ? '内部端口需在 1–65535 之间'
      : effectiveExternalPort !== '' && (Number(effectiveExternalPort) < 1 || Number(effectiveExternalPort) > 65535)
        ? '外部端口需在 1–65535 之间'
        : null

  const canSubmit =
    targetIp.trim() !== '' &&
    !targetBlocked &&
    Number(internalPort) > 0 &&
    Number(internalPort) <= 65535 &&
    Number(effectiveExternalPort) > 0 &&
    Number(effectiveExternalPort) <= 65535 &&
    !leaseError &&
    !portError

  const create = useMutation({
    mutationFn: (input: PortMappingCreateInput) => createPortMapping(input),
    onSuccess: (m) => {
      onToast(`已创建映射 ${m.protocol} ${m.external_port} → ${m.internal_ip}:${m.internal_port}`, 'success')
      void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
      void queryClient.invalidateQueries({ queryKey: queryKeys.system })
      void queryClient.invalidateQueries({ queryKey: queryKeys.health })
      setConflict(null)
      setFormError(null)
      setTargetReject(null)
      setInternalPort('')
      if (!syncPorts) setExternalPort('')
      setCustomLease('')
    },
    onError: (err: unknown, input) => {
      const code = apiErrorCode(err)
      if (code === 'target_not_allowed') {
        const body = err instanceof ApiError ? (err.body as PortMappingErrorBody | undefined) : undefined
        setTargetReject({
          message: body?.error || (err instanceof Error ? err.message : '该目标不被路由器允许'),
          allowed: body?.allowed_ips,
        })
        setConflict(null)
        setFormError(null)
        return
      }
      if (isConflictError(err)) {
        const apiErr = err as ApiError
        setConflict({ kind: 'conflict', existing: (apiErr.body as PortMappingErrorBody | undefined)?.existing, message: apiErr.message })
        return
      }
      if (isTableFullError(err)) {
        setFormError(
          err instanceof Error && err.message
            ? `映射表已满：${err.message}`
            : '映射表已满：路由器端口映射条目已达上限，请先删除不用的映射后再试。',
        )
        void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
        return
      }
      if (err instanceof ApiError && err.status === 502) {
        setFormError(`路由器错误：${apiErrorDetail(err)}`)
        return
      }
      if (err instanceof ApiError && err.status === 503) {
        setFormError('UPnP 服务已禁用或未就绪（503）：无法下发端口映射。请检查后端 UPnP 模块是否启动，或是否设置了 LANTERN_UPNP_DISABLED=1。')
        return
      }
      if (err instanceof ApiError && err.status === 400) {
        setFormError(`参数校验失败：${err.message}`)
        return
      }
      if (err instanceof ApiError && err.status === 404) {
        setFormError('当前后端不支持 UPnP 下发（接口不可用，404），无法创建映射。')
        return
      }
      const msg = err instanceof Error ? err.message : '未知错误'
      setFormError(`创建失败：${msg}（协议 ${input.protocol}，外部端口 ${input.external_port}）`)
    },
  })

  const submit = (overwrite: boolean) => {
    if (!canSubmit) return
    setFormError(null)
    setTargetReject(null)
    create.mutate({
      protocol,
      external_port: Number(effectiveExternalPort),
      internal_port: Number(internalPort),
      internal_ip: targetIp.trim(),
      name: name.trim() || undefined,
      lease_duration: leaseSeconds,
      device_id: linkedDevice?.id,
      overwrite: overwrite || undefined,
    })
  }

  return (
    <form
      className="border-b border-white/8 bg-white/[0.02] px-3 py-3 sm:px-5 sm:py-4"
      onSubmit={(e) => {
        e.preventDefault()
        setConflict(null)
        submit(false)
      }}
      data-testid="upnp-create-form"
    >
      <div className="grid grid-cols-2 gap-x-4 gap-y-3 md:grid-cols-12">
        {/* ---------------- Left: guided fields ---------------- */}
        <div className="col-span-2 space-y-3 md:col-span-8">
          {prefillTailnet && (
            <div className="flex items-start gap-2 rounded-xl border border-teal-300/25 bg-teal-400/8 px-3 py-2 text-[11.5px] text-teal-100">
              <Waypoints size={13} className="mt-0.5 shrink-0 text-teal-300" />
              <span>
                <span className="font-medium">{deviceTitle(prefillDevice!)}</span> 是 Tailscale 节点，不支持 UPnP 映射（tailnet 设备无需手动建映射，Tailscale 会自动管理穿透）。已默认改为映射本机服务。
              </span>
            </div>
          )}
          {prefillDevice && !prefillTailnet && (
            <div
              className={[
                'flex items-start gap-2 rounded-xl border px-3 py-2 text-[11.5px]',
                targetBlocked
                  ? 'border-amber-300/35 bg-amber-400/10 text-amber-100'
                  : 'border-cyan-300/20 bg-cyan-400/8 text-cyan-100',
              ].join(' ')}
              data-testid="upnp-prefill-banner"
            >
              {targetBlocked ? (
                <AlertTriangle size={13} className="mt-0.5 shrink-0 text-amber-300" />
              ) : (
                <Server size={13} className="mt-0.5 shrink-0" />
              )}
              <span>
                正在为 <span className="font-medium">{deviceTitle(prefillDevice)}</span>（{prefillDevice.ip || '无 IP'}）添加映射
                {targetBlocked && (
                  <>
                    ：该光猫只允许映射到本机{localIp ? ` ${localIp}` : ''}，指向其他设备会被拒绝（UPnP 402 Invalid Args）。
                    <button
                      type="button"
                      className="ml-2 rounded-md border border-amber-300/40 px-2 py-0.5 text-[11px] text-amber-100 hover:bg-amber-400/15"
                      onClick={() => setTargetKey('local')}
                    >
                      改为本机
                    </button>
                  </>
                )}
              </span>
            </div>
          )}

          {/* Step 1: target + service preset */}
          <div>
            <div className="mb-1.5 flex items-center gap-2 text-[11.5px] font-medium text-slate-300">
              <span className="flex h-4 w-4 items-center justify-center rounded-full bg-cyan-400/15 font-mono text-[10px] text-cyan-200">1</span>
              映射目标
            </div>
            <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
              <label className="block">
                <span className="mb-1 block text-[10.5px] text-slate-500">目标（仅局域网设备）</span>
                <select
                  value={targetKey}
                  onChange={(e) => {
                    setTargetKey(e.target.value)
                    setTargetReject(null)
                    setConflict(null)
                    setFormError(null)
                  }}
                  aria-label="映射目标"
                  data-testid="upnp-target-select"
                  className="w-full rounded-xl border border-white/10 bg-ink-800 px-2.5 py-2 text-[12.5px] text-slate-200 outline-none focus:border-cyan-300/40"
                >
                  <option value="local" disabled={!localIp}>
                    本机（LANtern 宿主机）{localIp ? ` · ${localIp}` : ' · 未检测到本机 IP'}
                  </option>
                  {lanDevices.length > 0 && (
                    <optgroup label="其他局域网设备">
                      {lanDevices.map((d) => {
                        const usable = Boolean(d.ip) && isLocalIp(d.ip)
                        return (
                          <option key={d.id} value={`d:${d.id}`} disabled={onlyLocal && !usable}>
                            {deviceTitle(d)}（{d.ip || '无 IP'}）
                            {usable ? ' · 本机' : onlyLocal ? ` · 仅本机${localIp ? ` ${localIp}` : ''} 可写` : ' · 非本机'}
                          </option>
                        )
                      })}
                    </optgroup>
                  )}
                  {tailnetCount > 0 && (
                    <optgroup label="Tailscale 节点（不可用于 UPnP）">
                      <option disabled value="__tailnet_note__">
                        {tailnetCount} 个 Tailscale 节点无需 UPnP（Tailscale 自动管理穿透）
                      </option>
                    </optgroup>
                  )}
                </select>
                <span className="mt-1 block text-[10.5px] leading-relaxed text-slate-500">
                  映射指向的局域网 IP：本机 <span className="font-mono text-slate-400">{localIp || '未知'}</span>
                  {onlyLocal ? `（此光猫只允许映射到本机${localIp ? ` ${localIp}` : ''}）` : '；本光猫仅允许本机，其他目标可能被拒绝'}。
                  Tailscale 节点 IP 是 100.x，不是局域网地址，不能作为 UPnP 目标。
                </span>
                {targetNonLocal && (
                  <div
                    className={[
                      'mt-1.5 flex items-start gap-1.5 rounded-lg border px-2.5 py-1.5 text-[11px] leading-relaxed',
                      targetBlocked
                        ? 'border-amber-300/35 bg-amber-400/10 text-amber-100'
                        : 'border-amber-300/25 bg-amber-400/8 text-amber-200/90',
                    ].join(' ')}
                    role="alert"
                    data-testid="upnp-nonlocal-warning"
                  >
                    <AlertTriangle size={12} className="mt-0.5 shrink-0 text-amber-300" />
                    <span>
                      {targetBlocked ? (
                        <>
                          当前目标 <span className="font-mono">{targetIp}</span> 不是本机：该光猫只允许映射到本机
                          {localIp ? ` ${localIp}` : ''}，提交会被拒绝（UPnP 402 Invalid Args）。请改为本机或在该设备上自行创建。
                        </>
                      ) : (
                        <>
                          当前目标 <span className="font-mono">{targetIp}</span> 不是本机：华为光猫通常只允许映射到本机
                          {localIp ? ` ${localIp}` : ''}，提交可能被路由器拒绝。
                        </>
                      )}
                    </span>
                  </div>
                )}
              </label>

              <label className="block">
                <span className="mb-1 block text-[10.5px] text-slate-500">服务预设（本机常见服务）</span>
                <select
                  value={presetId}
                  onChange={(e) => pickPreset(e.target.value)}
                  aria-label="服务预设"
                  data-testid="upnp-preset-select"
                  className="w-full rounded-xl border border-white/10 bg-ink-800 px-2.5 py-2 text-[12.5px] text-slate-200 outline-none focus:border-cyan-300/40"
                >
                  {SERVICE_PRESETS.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.port > 0 ? `${p.label} · ${p.protocol} ${p.port}` : p.label}
                    </option>
                  ))}
                </select>
                <span className="mt-1 block text-[10.5px] leading-relaxed text-slate-500">
                  选中后自动填入内部端口（如 SSH 22、Traefik 80/443、LANtern 18080、totoro-panel 2080）；选「自定义…」手动填写。
                </span>
              </label>
            </div>
            <div className="mt-1.5 flex items-center gap-1.5 text-[10.5px] text-slate-500">
              <Server size={11} className="shrink-0 text-slate-600" />
              关联设备：
              {linkedDevice ? (
                <span className="text-slate-400">
                  {deviceTitle(linkedDevice)}（device_id {linkedDevice.id}）
                </span>
              ) : (
                <span>不关联设备（仅按 IP 记录）</span>
              )}
              <span className="text-slate-600">· 用于在台账与映射列表里显示设备名</span>
            </div>
          </div>

          {/* Step 2: protocol & ports */}
          <div>
            <div className="mb-1.5 flex items-center gap-2 text-[11.5px] font-medium text-slate-300">
              <span className="flex h-4 w-4 items-center justify-center rounded-full bg-cyan-400/15 font-mono text-[10px] text-cyan-200">2</span>
              端口与协议
            </div>
            <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
              <Field label="协议" hint="TCP 最常见（SSH / HTTP / RDP）；UDP 用于游戏、ZeroTier、Tailscale 等。">
                <select
                  value={protocol}
                  onChange={(e) => setProtocol(e.target.value as 'TCP' | 'UDP')}
                  data-testid="upnp-protocol-select"
                  className="w-full rounded-xl border border-white/10 bg-ink-800 px-2.5 py-2 text-[12.5px] text-slate-200 outline-none focus:border-cyan-300/40"
                >
                  <option value="TCP">TCP（最常见）</option>
                  <option value="UDP">UDP（游戏 / ZeroTier / Tailscale）</option>
                </select>
              </Field>
              <Field
                label="内部端口（x99 上的服务端口）"
                hint="服务实际监听的端口，如 SSH 22、Traefik 80/443、LANtern 18080。"
              >
                <input
                  value={internalPort}
                  onChange={(e) => changeInternalPort(e.target.value.replace(/\D/g, '').slice(0, 5))}
                  inputMode="numeric"
                  placeholder="例如 22"
                  required
                  data-testid="upnp-internal-port"
                  className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-2 font-mono text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
                />
              </Field>
              <Field
                label="外部端口（公网访问端口 1–65535）"
                hint={
                  syncPorts
                    ? '与内部端口相同（联动中）。关闭下方联动后可单独指定；运营商可能封锁 80/443/8080，可改用高位端口（如 2222）。'
                    : '公网访问用的端口；运营商可能封锁 80/443/8080，可改用高位端口（如 2222）。'
                }
              >
                <input
                  value={effectiveExternalPort}
                  onChange={(e) => setExternalPort(e.target.value.replace(/\D/g, '').slice(0, 5))}
                  inputMode="numeric"
                  placeholder="默认同内部端口"
                  required
                  disabled={syncPorts}
                  data-testid="upnp-external-port"
                  className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-2 font-mono text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40 disabled:cursor-not-allowed disabled:opacity-60"
                />
              </Field>
            </div>
            <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1.5">
              <label className="inline-flex cursor-pointer items-center gap-2 text-[11.5px] text-slate-300">
                <button
                  type="button"
                  role="switch"
                  aria-checked={syncPorts}
                  aria-label="外部端口与内部端口相同"
                  data-testid="upnp-sync-toggle"
                  onClick={() => toggleSync(!syncPorts)}
                  className={[
                    'relative h-5 w-9 shrink-0 rounded-full transition-colors',
                    syncPorts ? 'bg-cyan-400/80' : 'bg-white/12',
                  ].join(' ')}
                >
                  <span
                    className={[
                      'absolute top-0.5 h-4 w-4 rounded-full bg-slate-950 shadow transition-transform',
                      syncPorts ? 'translate-x-[18px]' : 'translate-x-0.5',
                    ].join(' ')}
                  />
                </button>
                外部端口与内部端口相同
                <span className="text-[10.5px] text-slate-500">（推荐；关闭后可单独指定外部端口）</span>
              </label>
              {portError && (
                <span className="text-[11px] text-rose-300" role="alert">
                  {portError}
                </span>
              )}
            </div>
          </div>

          {/* Step 3: lease + description */}
          <div>
            <div className="mb-1.5 flex items-center gap-2 text-[11.5px] font-medium text-slate-300">
              <span className="flex h-4 w-4 items-center justify-center rounded-full bg-cyan-400/15 font-mono text-[10px] text-cyan-200">3</span>
              租约与描述
            </div>
            <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
              <Field
                label="租约"
                hint="0 = 永久（推荐）。>0 = 到期后光猫自动删除；LANtern 自有映射会在到期前自动续期，光猫重启后 LANtern 启动时自动重建自有映射。"
              >
                <select
                  value={leaseChoice}
                  onChange={(e) => setLeaseChoice(e.target.value)}
                  data-testid="upnp-lease-select"
                  className="w-full rounded-xl border border-white/10 bg-ink-800 px-2.5 py-2 text-[12.5px] text-slate-200 outline-none focus:border-cyan-300/40"
                >
                  {LEASE_PRESETS.map((p) => (
                    <option key={p.value} value={p.value}>
                      {p.label}
                    </option>
                  ))}
                </select>
              </Field>
              {leaseChoice === 'custom' && (
                <Field label="自定义租约（秒，最大 604800）" hint="例如 3600 = 1 小时；到期前 LANtern 会自动续期。">
                  <input
                    value={customLease}
                    onChange={(e) => setCustomLease(e.target.value.replace(/\D/g, '').slice(0, 7))}
                    inputMode="numeric"
                    placeholder="例如 3600"
                    aria-invalid={Boolean(leaseError)}
                    data-testid="upnp-custom-lease"
                    className={[
                      'w-full rounded-xl border bg-white/[0.04] px-2.5 py-2 font-mono text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600',
                      leaseError ? 'border-rose-400/50 focus:border-rose-300/60' : 'border-white/10 focus:border-cyan-300/40',
                    ].join(' ')}
                  />
                </Field>
              )}
              <Field
                label="描述（可选，方便在光猫上辨认）"
                hint={
                  <>
                    会以 <span className="font-mono text-slate-400">lantern: </span> 前缀注册到光猫，标明是 LANtern 自有映射；留空则使用默认名。
                  </>
                }
                className={leaseChoice === 'custom' ? '' : 'sm:col-span-2'}
              >
                <input
                  value={name}
                  onChange={(e) => {
                    nameTouched.current = true
                    setName(e.target.value)
                  }}
                  placeholder="例如：x99 SSH 公网访问"
                  data-testid="upnp-name-input"
                  className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-2 text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
                />
              </Field>
            </div>
            {leaseError && (
              <div className="mt-1 text-[11px] text-rose-300" role="alert">
                {leaseError}
              </div>
            )}
          </div>

          {/* Summary + submit */}
          <div className="flex flex-col gap-2 border-t border-white/5 pt-3 sm:flex-row sm:flex-wrap sm:items-center sm:justify-between">
            <div className="min-w-0 text-[11.5px] text-slate-400">
              {internalPort && targetIp ? (
                <span>
                  将创建：公网{' '}
                  <span className="font-mono text-cyan-200">
                    {protocol} {effectiveExternalPort || '?'}
                  </span>{' '}
                  →{' '}
                  <span className="font-mono text-slate-200">
                    {targetIp}:{internalPort}
                  </span>
                  <span className="text-slate-500">（{targetLabel}）</span>
                </span>
              ) : (
                <span className="text-slate-500">选择目标并填写端口后即可创建。</span>
              )}
            </div>
            <button
              type="submit"
              disabled={!canSubmit || create.isPending}
              data-testid="upnp-submit"
              className="min-h-10 w-full rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 disabled:cursor-not-allowed disabled:opacity-40 sm:w-auto"
            >
              {create.isPending ? '提交中…' : '创建映射'}
            </button>
          </div>
          {targetBlocked && (
            <div className="text-[11px] text-amber-200/80">
              当前目标不可提交：光猫只允许映射到本机{localIp ? ` ${localIp}` : ''}。点击上方「改为本机」或重新选择目标。
            </div>
          )}
          <p className="text-[11px] text-slate-500">
            端口映射会把内网服务暴露到公网。请确认内部服务已启用认证 / HTTPS，不用的映射及时删除。
          </p>

          {/* 409 target_not_allowed (non-local target / ONT 402) */}
          {targetReject && (
            <div
              className="flex items-start gap-2 rounded-xl border border-rose-400/35 bg-rose-500/10 px-3 py-2.5 text-[12px] leading-relaxed text-rose-100"
              role="alert"
              data-testid="upnp-target-rejected"
            >
              <AlertTriangle size={14} className="mt-0.5 shrink-0 text-rose-300" />
              <div className="min-w-0">
                <div className="font-medium">路由器拒绝了该目标</div>
                <div className="mt-0.5 break-words text-rose-100/90">{targetReject.message}</div>
                {(targetReject.allowed?.length ?? 0) > 0 && (
                  <div className="mt-1 font-mono text-[11px] text-rose-200/90">
                    允许的目标：{targetReject.allowed!.join('、')}
                  </div>
                )}
                <div className="mt-1 text-[11px] text-rose-200/80">
                  请把「映射目标」改回本机、把内部 IP 改为允许的地址，或改到对应设备上自行创建。
                </div>
              </div>
            </div>
          )}

          {formError && (
            <div
              className="flex items-start gap-2 rounded-xl border border-rose-400/30 bg-rose-500/10 px-3 py-2 text-[12px] text-rose-100"
              role="alert"
              data-testid="upnp-form-error"
            >
              <XCircle size={14} className="mt-0.5 shrink-0 text-rose-300" />
              {formError}
            </div>
          )}

          {/* 409 conflict -> overwrite confirmation */}
          {conflict && (
            <div
              className="flex flex-col gap-2 rounded-xl border border-amber-300/35 bg-amber-400/10 px-3 py-2.5 text-[12px] text-amber-100"
              role="alertdialog"
              aria-label="端口冲突覆盖确认"
              data-testid="upnp-conflict"
            >
              <div className="flex items-start gap-2">
                <AlertTriangle size={15} className="mt-0.5 shrink-0 text-amber-300" />
                <div>
                  <div className="font-medium">端口已被占用，是否覆盖？</div>
                  <div className="mt-0.5 text-amber-200/80">
                    {conflict.message || '已存在相同协议与外部端口的映射'}
                    {conflict.existing && (
                      <span className="mt-1 block font-mono text-[11px] text-amber-200/90">
                        现有：{conflict.existing.protocol} {conflict.existing.external_port} →{' '}
                        {conflict.existing.internal_ip}:{conflict.existing.internal_port}
                        {conflict.existing.name ? `（${conflict.existing.name}）` : ''}
                        {isExternal(conflict.existing) ? ' · 外部创建' : ''}
                      </span>
                    )}
                  </div>
                </div>
              </div>
              {conflict.existing && isExternal(conflict.existing) && (
                <div className="rounded-lg border border-rose-400/25 bg-rose-500/10 px-2.5 py-1.5 text-[11.5px] text-rose-100">
                  注意：该端口由外部程序创建（非 LANtern 管理），覆盖可能影响其他服务。
                </div>
              )}
              <div className="flex justify-end gap-2">
                <button
                  type="button"
                  onClick={() => setConflict(null)}
                  className="rounded-lg px-3 py-1.5 text-[12px] text-slate-300 hover:bg-white/8"
                >
                  取消
                </button>
                <button
                  type="button"
                  disabled={create.isPending}
                  onClick={() => submit(true)}
                  className="rounded-lg bg-gradient-to-r from-amber-400 to-orange-500 px-3.5 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-50"
                >
                  {create.isPending ? '覆盖中…' : '确认覆盖'}
                </button>
              </div>
            </div>
          )}
        </div>

        {/* ---------------- Right: help panel ---------------- */}
        <aside className="col-span-2 md:col-span-4">
          <div className="rounded-2xl border border-white/8 bg-white/[0.025] p-3">
            <button
              type="button"
              onClick={() => setHelpOpen((v) => !v)}
              aria-expanded={helpOpen}
              aria-controls="upnp-help-body"
              data-testid="upnp-help-toggle"
              className="flex w-full items-center gap-2 text-left text-[12px] font-medium text-cyan-100"
            >
              {helpOpen ? (
                <ChevronDown size={14} className="text-cyan-300" />
              ) : (
                <ChevronRight size={14} className="text-cyan-300" />
              )}
              <Lightbulb size={14} className="text-cyan-300" />
              创建 UPnP 映射前请看
            </button>
            {helpOpen && (
              <div id="upnp-help-body" className="mt-2.5 space-y-2.5 text-[11px] leading-relaxed text-slate-400">
                <div className="flex items-start gap-1.5">
                  <Info size={12} className="mt-0.5 shrink-0 text-cyan-300/80" />
                  <span>
                    <span className="font-medium text-slate-300">用途：</span>
                    只用于把跑在 <span className="font-medium text-slate-300">x99（本机）</span> 上的服务暴露到公网，例如 SSH 22、Traefik 80/443、LANtern 18080、totoro-panel 2080、RDP 3389。
                  </span>
                </div>
                <div className="flex items-start gap-1.5">
                  <AlertTriangle size={12} className="mt-0.5 shrink-0 text-amber-300/80" />
                  <span>
                    <span className="font-medium text-slate-300">本光猫限制：</span>
                    只接受指向本机 <span className="font-mono text-slate-300">{localIp || '192.168.1.59'}</span>{' '}
                    的映射，指向其他局域网设备会被拒绝（UPnP 402 Invalid Args）；同一协议 + 外部端口已被占用时会提示覆盖；映射表约 64 条上限；光猫重启后条目可能丢失，LANtern 启动时会自动重建自有映射。
                  </span>
                </div>
                <div className="flex items-start gap-1.5">
                  <Waypoints size={12} className="mt-0.5 shrink-0 text-teal-300/80" />
                  <span>
                    <span className="font-medium text-slate-300">Tailscale / ZeroTier 不需要手动创建：</span>
                    它们会自己做 NAT 穿透并在光猫上创建映射（列表里显示为「外部创建」，如 tailscale-portmap）。tailnet 设备 IP 是 100.x，不是局域网地址，不能作为 UPnP 目标。
                  </span>
                </div>
                <div className="flex items-start gap-1.5">
                  <ShieldAlert size={12} className="mt-0.5 shrink-0 text-rose-300/80" />
                  <span>
                    <span className="font-medium text-slate-300">安全提醒：</span>
                    暴露到公网前请确认服务有认证或 HTTPS；运营商可能封锁 80/443/8080，可改用高位外部端口；不用的映射及时删除。
                  </span>
                </div>
                <div className="flex items-start gap-1.5 border-t border-white/5 pt-2 text-slate-500">
                  <Monitor size={12} className="mt-0.5 shrink-0" />
                  <span>看到「外部创建」的条目（Tailscale / ZeroTier 等）请不要随意删除。</span>
                </div>
              </div>
            )}
          </div>
        </aside>
      </div>
    </form>
  )
}

function Field({
  label,
  hint,
  className,
  children,
}: {
  label: string
  hint?: React.ReactNode
  className?: string
  children: React.ReactNode
}) {
  return (
    <label className={`block ${className ?? ''}`}>
      <span className="mb-1 block text-[10.5px] text-slate-400">{label}</span>
      {children}
      {hint && <span className="mt-1 block text-[10.5px] leading-relaxed text-slate-500">{hint}</span>}
    </label>
  )
}
