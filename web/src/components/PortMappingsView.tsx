import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  CheckCircle2,
  Clock,
  Globe,
  HelpCircle,
  Info,
  Plus,
  RefreshCw,
  Router,
  RotateCw,
  Search,
  ServerCog,
  Trash2,
  Unplug,
  WifiOff,
  XCircle,
} from 'lucide-react'
import {
  ApiError,
  createPortMapping,
  deletePortMapping,
  errorMessage,
  renewPortMapping,
  syncPortMappings,
} from '../api/client'
import type { Device, PortMapping, PortMappingCreateInput, RouterStatus, UpnpSystemStatus } from '../api/types'
import { usePortMappingsQuery, queryKeys } from '../hooks/queries'
import {
  deviceTitle,
  formatLease,
  formatLeaseRemaining,
  parseServerTime,
  relativeFromDate,
} from '../lib/deviceMeta'
import { useNav } from './NavContext'
import { useToast } from './Toast'

interface PortMappingsViewProps {
  devices: Device[]
  demo: boolean
  prefillDevice: Device | null
  /** UPnP capability from /api/system or /api/health; used when the list
   * response doesn't include a router block (older/placeholder backend). */
  upnpCapability?: { available: boolean; reason?: string }
  /** UPnP status block from /api/system (used as fallback router info). */
  systemUpnp?: UpnpSystemStatus
  /** LAN interface IP of the LANtern host (/api/system interface.ip); a mapping
   *  pointing here targets the host itself rather than an unknown device. */
  interfaceIp?: string
  onToast: (message: string, kind?: 'info' | 'success' | 'warn') => void
}

/**
 * How a mapping's internal target relates to the LAN and the discovered device
 * list. Purely informational — nothing is hidden or deleted based on this.
 */
type TargetState =
  | { kind: 'device'; device: Device; online: boolean }
  | { kind: 'host' }
  | { kind: 'unknown' }

function resolveTarget(m: PortMapping, devices: Device[], interfaceIp?: string): TargetState {
  const linked = m.device_id != null ? devices.find((d) => d.id === m.device_id) : undefined
  if (linked) return { kind: 'device', device: linked, online: linked.online }
  const byIp = m.internal_ip ? devices.find((d) => d.ip === m.internal_ip) : undefined
  if (byIp) return { kind: 'device', device: byIp, online: byIp.online }
  if (interfaceIp && m.internal_ip === interfaceIp) return { kind: 'host' }
  return { kind: 'unknown' }
}

type ConflictState = { kind: 'conflict'; existing?: PortMapping; message: string } | null

/** Backend validation limit: lease_duration max 604800 s (7 days); 0 = permanent. */
const MAX_LEASE_SECONDS = 604800

const LEASE_PRESETS: { value: string; label: string }[] = [
  { value: '0', label: '永久' },
  { value: '60', label: '60 秒（1 分钟）' },
  { value: '120', label: '120 秒（2 分钟）' },
  { value: '600', label: '600 秒（10 分钟）' },
  { value: '7200', label: '7200 秒（2 小时）' },
  { value: '86400', label: '86400 秒（1 天）' },
  { value: 'custom', label: '自定义…' },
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

/**
 * Whether a mapping is NOT owned by LANtern. The backend's `owned` flag is
 * authoritative; `source` ("lantern" | "upnp") is a fallback for older payloads.
 */
function isExternal(m: PortMapping): boolean {
  if (typeof m.owned === 'boolean') return !m.owned
  return !(m.source === 'lantern' || m.source === 'manual')
}

/** 409 with code=table_full (or table-full wording from older backends). */
function isTableFullError(err: unknown): boolean {
  if (!(err instanceof ApiError) || err.status !== 409) return false
  const code = apiErrorCode(err)
  if (code === 'table_full') return true
  if (code) return false
  const msg = err.message.toLowerCase()
  return msg.includes('满') || msg.includes('full') || msg.includes('capacity') || msg.includes('limit')
}

/** 409 with code=conflict: port already mapped by a non-owned entry, can overwrite. */
function isConflictError(err: unknown): boolean {
  if (!(err instanceof ApiError) || err.status !== 409) return false
  const code = apiErrorCode(err)
  if (code === 'conflict') return true
  if (code) return false
  return !isTableFullError(err)
}

function existingFromError(err: ApiError): PortMapping | undefined {
  const body = err.body as { existing?: PortMapping } | undefined
  return body?.existing
}

export function PortMappingsView({
  devices,
  demo,
  prefillDevice,
  upnpCapability,
  systemUpnp,
  interfaceIp,
  onToast,
}: PortMappingsViewProps) {
  const { data, isError, isLoading, error, refetch, isFetching } = usePortMappingsQuery()
  const queryClient = useQueryClient()
  const nav = useNav()
  const toast = useToast()

  const mappings = data?.mappings ?? []
  // Prefer the router block from GET /api/port-mappings; fall back to the
  // UPnP summary in /api/system, then to the capability flag.
  const fallbackRouter: RouterStatus | undefined = systemUpnp
    ? {
        available: systemUpnp.available ?? upnpCapability?.available ?? false,
        capacity: systemUpnp.capacity_estimate,
        used: systemUpnp.used,
        control_url: systemUpnp.control_url,
        last_sync_at: systemUpnp.last_sync_at,
        last_error: systemUpnp.last_error || (systemUpnp.available === false ? systemUpnp.reason : undefined),
        degraded: systemUpnp.degraded,
        degraded_reason: systemUpnp.degraded_reason,
      }
    : upnpCapability
      ? { available: upnpCapability.available, last_error: upnpCapability.available ? undefined : upnpCapability.reason }
      : undefined
  const router: RouterStatus | undefined = data?.router ?? fallbackRouter
  // Router block comes from the UPnP-aware backend. When absent, fall back to
  // the UPnP capability flag; if that is also unavailable, stay read-only.
  const upnpAvailable = router ? router.available !== false : true
  const upnpReason =
    router?.last_error ||
    (router?.available === false ? router?.last_error || (upnpCapability?.available === false ? upnpCapability.reason : '路由器 UPnP 不可达') : upnpCapability?.reason)
  // Router-level read-only degraded mode (table full / write failures).
  const routerDegraded = router?.degraded === true
  const degradedReason = router?.degraded_reason || ''
  // --- degraded / unsupported states ---
  const notFound = isError && error instanceof ApiError && error.status === 404
  const serverError = isError && (!(error instanceof ApiError) || error.status >= 500 || error.status === 0)
  // Writes are blocked when UPnP is unavailable or the table is in read-only degraded mode.
  const canWrite = upnpAvailable && !routerDegraded && !demo && !notFound
  const capacity = router?.capacity && router.capacity > 0 ? router.capacity : 64
  const used = router?.used ?? mappings.length

  // --- list filters ---
  const [query, setQuery] = useState('')

  // --- form state (prefilled when coming from a device context menu) ---
  const [formOpen, setFormOpen] = useState(Boolean(prefillDevice))
  const [protocol, setProtocol] = useState<'TCP' | 'UDP'>('TCP')
  const [externalPort, setExternalPort] = useState('')
  const [internalPort, setInternalPort] = useState('')
  const [internalIP, setInternalIP] = useState(prefillDevice?.ip ?? '')
  const [name, setName] = useState(prefillDevice ? `${deviceTitle(prefillDevice)} 映射` : '')
  const [deviceId, setDeviceId] = useState<number | ''>(prefillDevice?.id ?? '')
  const [leaseChoice, setLeaseChoice] = useState('0')
  const [customLease, setCustomLease] = useState('')
  const [conflict, setConflict] = useState<ConflictState>(null)
  const [formError, setFormError] = useState<string | null>(null)

  // Re-apply prefill if the parent swaps the target while mounted.
  useEffect(() => {
    if (!prefillDevice) return
    setFormOpen(true)
    setDeviceId(prefillDevice.id)
    if (prefillDevice.ip) setInternalIP(prefillDevice.ip)
    setName(`${deviceTitle(prefillDevice)} 映射`)
  }, [prefillDevice])

  const leaseSeconds = useMemo(() => {
    if (leaseChoice === 'custom') {
      const n = Number(customLease)
      return Number.isFinite(n) && n > 0 ? Math.floor(n) : 0
    }
    return Number(leaseChoice) || 0
  }, [leaseChoice, customLease])

  // Client-side guard mirroring the backend validation (max 7 days).
  const leaseTooLong = leaseSeconds > MAX_LEASE_SECONDS
  const leaseError = leaseTooLong
    ? `租约最长 ${MAX_LEASE_SECONDS} 秒（7 天）；0 表示永久`
    : leaseChoice === 'custom' && customLease !== '' && Number(customLease) === 0
      ? '自定义租约必须大于 0；需要永久请选择「永久」'
      : null

  const canSubmit =
    internalIP.trim() !== '' &&
    Number(externalPort) > 0 &&
    Number(externalPort) <= 65535 &&
    Number(internalPort) > 0 &&
    Number(internalPort) <= 65535 &&
    !leaseError &&
    canWrite

  const create = useMutation({
    mutationFn: (input: PortMappingCreateInput) => createPortMapping(input),
    onSuccess: (m) => {
      onToast(`已创建映射 ${m.protocol} ${m.external_port} → ${m.internal_ip}:${m.internal_port}`, 'success')
      void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
      void queryClient.invalidateQueries({ queryKey: queryKeys.system })
      setConflict(null)
      setFormError(null)
      setExternalPort('')
      setInternalPort('')
      setCustomLease('')
    },
    onError: (err: unknown, input) => {
      if (isConflictError(err)) {
        const apiErr = err as ApiError
        setConflict({ kind: 'conflict', existing: existingFromError(apiErr), message: apiErr.message })
        return
      }
      if (isTableFullError(err)) {
        // Prefer the backend's own wording (e.g. "映射表已满（64 条），请先删除已有映射").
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
        // Backend validation message (e.g. lease_duration too large, invalid IPv4).
        setFormError(`参数校验失败：${err.message}`)
        return
      }
      if (err instanceof ApiError && err.status === 404) {
        setFormError('当前后端不支持 UPnP 下发（接口不可用，404），无法创建映射。')
        return
      }
      // Unknown / network errors
      const msg = err instanceof Error ? err.message : '未知错误'
      setFormError(`创建失败：${msg}（协议 ${input.protocol}，外部端口 ${input.external_port}）`)
    },
  })

  const sync = useMutation({
    mutationFn: syncPortMappings,
    onSuccess: (fresh) => {
      onToast('已与路由器重新对账并刷新列表', 'success')
      if (fresh) queryClient.setQueryData(queryKeys.portMappings, fresh)
      void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
      void queryClient.invalidateQueries({ queryKey: queryKeys.system })
      void queryClient.invalidateQueries({ queryKey: queryKeys.health })
    },
    onError: (err: unknown) => {
      // Endpoint may not exist yet / router unavailable: fall back to GET refresh.
      const status = err instanceof ApiError ? err.status : 0
      if (status === 404 || status === 405) {
        void refetch()
        onToast('同步接口暂不可用，已刷新列表', 'info')
      } else if (status === 503) {
        onToast('UPnP 服务已禁用或未就绪（503），无法同步', 'warn')
      } else {
        onToast(`同步失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
      }
    },
  })

  const remove = useMutation({
    mutationFn: ({ id, force }: { id: number; force: boolean }) => deletePortMapping(id, force),
    onSuccess: () => {
      onToast('映射已删除', 'success')
      void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
      void queryClient.invalidateQueries({ queryKey: queryKeys.system })
      void queryClient.invalidateQueries({ queryKey: queryKeys.health })
    },
    onError: (err: unknown) => {
      const code = apiErrorCode(err)
      const invalidate = () => {
        // Always resync so the list reflects what is actually on the router.
        void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
        void queryClient.invalidateQueries({ queryKey: queryKeys.system })
        void queryClient.invalidateQueries({ queryKey: queryKeys.health })
      }
      if (code === 'delete_rejected') {
        // Router refused (e.g. Huawei ONT 714): keep the row, show backend's
        // Chinese explanation and refresh from the router.
        const body = err instanceof ApiError ? (err.body as { error?: string } | undefined) : undefined
        onToast(`删除被路由器拒绝：${body?.error || (err instanceof Error ? err.message : '条目仍然存在')}`, 'warn')
        invalidate()
      } else if (code === 'not_owned') {
        // Server says the mapping isn't ours: if it sent the existing entry,
        // ask for force confirmation before retrying.
        const existing =
          err instanceof ApiError ? (err.body as { existing?: PortMapping } | undefined)?.existing : undefined
        if (existing) {
          void nav
            .confirm({
              title: '该映射由外部程序创建，强制删除？',
              message: `该映射不是 LANtern 创建的（来源：${existing.source || '外部'}）。\n强制删除会直接修改路由器上的映射表，可能影响其他应用。\n\n${existing.protocol} ${existing.external_port} → ${existing.internal_ip}:${existing.internal_port}`,
              confirmLabel: '强制删除',
              danger: true,
            })
            .then((ok) => {
              if (ok) remove.mutate({ id: existing.id, force: true })
            })
        } else {
          onToast(`删除被拒绝：${err instanceof Error ? err.message : '该映射不是 LANtern 创建的'}`, 'warn')
        }
        invalidate()
      } else if (err instanceof ApiError && err.status === 409) {
        onToast(`删除被拒绝：${err instanceof Error ? err.message : '该映射不是 LANtern 创建的'}`, 'warn')
        invalidate()
      } else if (err instanceof ApiError && err.status === 503) {
        onToast('UPnP 服务已禁用或未就绪（503），无法删除映射', 'warn')
      } else {
        onToast(`删除失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
      }
    },
  })

  const renew = useMutation({
    mutationFn: (id: number) => renewPortMapping(id),
    onSuccess: () => {
      onToast('映射已续期', 'success')
      void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
      void queryClient.invalidateQueries({ queryKey: queryKeys.system })
    },
    onError: (err: unknown) => {
      const status = err instanceof ApiError ? err.status : 0
      if (status === 404 || status === 405) {
        onToast('续期接口暂不可用', 'info')
      } else if (status === 503) {
        onToast('UPnP 服务已禁用或未就绪（503），无法续期', 'warn')
      } else if (isTableFullError(err)) {
        onToast(`续期失败：${err instanceof Error ? err.message : '映射表已满'}`, 'warn')
      } else {
        onToast(`续期失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
      }
    },
  })

  const submit = (overwrite: boolean) => {
    if (!canSubmit) return
    setFormError(null)
    create.mutate({
      protocol,
      external_port: Number(externalPort),
      internal_port: Number(internalPort),
      internal_ip: internalIP.trim(),
      name: name.trim() || undefined,
      lease_duration: leaseSeconds,
      device_id: deviceId === '' ? undefined : deviceId,
      overwrite: overwrite || undefined,
    })
  }

  const handleDelete = async (m: PortMapping) => {
    const nonLocalHint =
      m.deletable === false
        ? '\n\n注意：该映射的目标不是 LANtern 本机；华为光猫等设备只允许映射指向的设备删除自身条目，删除可能被路由器拒绝（届时请在原设备上删除或在光猫管理页面清理）。'
        : ''
    if (isExternal(m)) {
      const ok = await nav.confirm({
        title: '删除外部创建的映射？',
        message: `该映射不是 LANtern 创建的（来源：${m.source || '外部'}）。\n强制删除会直接修改路由器上的映射表，可能影响其他应用（如 Tailscale / ZeroTier）。\n\n${m.protocol} ${m.external_port} → ${m.internal_ip}:${m.internal_port}${nonLocalHint}`,
        confirmLabel: '强制删除',
        danger: true,
      })
      if (!ok) return
      remove.mutate({ id: m.id, force: true })
      return
    }
    if (m.deletable === false) {
      const ok = await nav.confirm({
        title: '删除该映射？',
        message: `${m.protocol} ${m.external_port} → ${m.internal_ip}:${m.internal_port}${nonLocalHint}`,
        confirmLabel: '尝试删除',
        danger: true,
      })
      if (!ok) return
    }
    // Owned mappings are deleted directly (no confirmation) unless the target
    // is not this host and the router may reject the delete.
    remove.mutate({ id: m.id, force: false })
  }

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return mappings
    return mappings.filter((m) =>
      [m.name, m.internal_ip, String(m.external_port), String(m.internal_port), m.protocol, m.source]
        .join(' ')
        .toLowerCase()
        .includes(q),
    )
  }, [mappings, query])

  const lastSyncDate = parseServerTime(router?.last_sync_at)

  // Target association summary (informational only — never hides a mapping).
  const unknownTargets = useMemo(
    () => mappings.filter((m) => resolveTarget(m, devices, interfaceIp).kind === 'unknown'),
    [mappings, devices, interfaceIp],
  )
  const offlineTargets = useMemo(
    () =>
      mappings.filter((m) => {
        const t = resolveTarget(m, devices, interfaceIp)
        return t.kind === 'device' && !t.online
      }),
    [mappings, devices, interfaceIp],
  )

  return (
    <div className="glass flex h-full flex-col overflow-hidden rounded-2xl">
      {/* Header */}
      <div className="flex flex-wrap items-center gap-3 border-b border-white/8 px-5 py-4">
        <div className="min-w-0">
          <div className="text-[14px] font-semibold text-slate-100">UPnP 端口映射</div>
          <div className="mt-0.5 text-[11px] text-slate-500">
            {demo
              ? '演示模式：后端不可达，无法管理真实路由器映射'
              : notFound
                ? '后端尚未提供 UPnP 接口（只读降级）'
                : !upnpAvailable
                  ? `UPnP 不可用${upnpReason ? `（${upnpReason}）` : ''}：只读展示已缓存的映射记录`
                  : routerDegraded
                    ? '映射表已满或写入失败：当前只读展示，仍对自有映射保活（不会淘汰任何条目）'
                    : '通过 UPnP IGD 读写路由器端口映射；自有映射可增删，外部映射需确认后强制删除'}
          </div>
        </div>
        <div className="flex-1" />
        <div className="relative">
          <Search size={13} className="absolute top-1/2 left-2.5 -translate-y-1/2 text-slate-500" />
          <input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="搜索端口 / IP / 描述"
            aria-label="搜索映射"
            className="w-[190px] rounded-xl border border-white/10 bg-white/[0.04] py-1.5 pr-3 pl-8 text-[12px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
          />
        </div>
        <button
          type="button"
          onClick={() => (upnpAvailable && !notFound ? sync.mutate() : void refetch())}
          disabled={sync.isPending || isFetching || demo}
          className="flex items-center gap-1.5 rounded-xl border border-white/10 bg-white/[0.04] px-3 py-1.5 text-[12px] text-slate-300 transition-colors hover:border-cyan-300/35 hover:text-cyan-200 disabled:cursor-not-allowed disabled:opacity-45"
          title="与路由器重新发现并对账（不可用时仅刷新列表）"
        >
          <RefreshCw size={13} className={sync.isPending || isFetching ? 'animate-spin' : ''} />
          {upnpAvailable && !notFound && !demo ? '同步' : '刷新'}
        </button>
        <button
          type="button"
          onClick={() => setFormOpen((v) => !v)}
          disabled={!canWrite}
          className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-3.5 py-2 text-[12px] font-semibold text-slate-950 hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-40"
          title={
            demo || notFound || !upnpAvailable
              ? 'UPnP 接口不可用，无法创建映射'
              : routerDegraded
                ? '映射表已满 / 写入失败，当前为只读降级状态，无法创建映射'
                : '新建端口映射'
          }
        >
          <Plus size={14} />
          新建映射
        </button>
      </div>

      {/* Router status strip */}
      <RouterStrip
        router={router}
        used={used}
        capacity={capacity}
        lastSyncDate={lastSyncDate}
        upnpAvailable={upnpAvailable}
        upnpReason={upnpReason}
        routerDegraded={routerDegraded}
        degradedReason={degradedReason}
        notFound={notFound}
        serverError={serverError}
        demo={demo}
        errorMessage={error instanceof Error ? error.message : undefined}
      />

      {/* Router-level read-only degraded notice (table full / write failures) */}
      {!demo && !notFound && !serverError && routerDegraded && (
        <div
          className="mx-5 mt-3 flex items-start gap-2.5 rounded-xl border border-amber-300/30 bg-amber-400/10 px-3.5 py-2.5 text-[11.5px] leading-relaxed text-amber-100"
          role="status"
        >
          <AlertTriangle size={15} className="mt-0.5 shrink-0 text-amber-300" />
          <div>
            <div className="font-medium">映射表只读降级（表满 / 写入失败）</div>
            <div className="text-amber-200/80">
              {degradedReason || '路由器端口映射表已满或写入被拒绝；LANtern 不会淘汰任何现有条目，仅对自有映射保活。请先删除不用的映射后重试。'}
              <span className="mt-0.5 block text-amber-200/70">
                已用 {used} / {capacity} 条；创建、覆盖与续期暂不可用，删除映射以释放空间后会自动恢复。
              </span>
            </div>
          </div>
        </div>
      )}

      {/* Degraded notice */}
      {(notFound || serverError) && (
        <div className="mx-5 mt-3 flex items-start gap-2.5 rounded-xl border border-amber-300/25 bg-amber-400/10 px-3.5 py-2.5 text-[11.5px] leading-relaxed text-amber-100">
          <Unplug size={15} className="mt-0.5 shrink-0 text-amber-300" />
          <div>
            {notFound ? (
              <>
                <div className="font-medium">UPnP 接口暂不可用（404）</div>
                <div className="text-amber-200/80">
                  后端当前未提供 /api/port-mappings 的 UPnP 实现，本页处于只读降级状态，无法读取或修改路由器映射。待 UPnP 模块合入后自动恢复。
                </div>
              </>
            ) : (
              <>
                <div className="font-medium">无法读取端口映射</div>
                <div className="text-amber-200/80">{errorMessage(undefined, error instanceof Error ? error.message : '后端不可达')}</div>
              </>
            )}
          </div>
        </div>
      )}

      {/* Target-association hints (informational; mappings are never hidden or deleted) */}
      {!isLoading && !isError && (unknownTargets.length > 0 || offlineTargets.length > 0) && (
        <div
          className="mx-5 mt-3 flex items-start gap-2.5 rounded-xl border border-slate-400/20 bg-slate-400/[0.07] px-3.5 py-2.5 text-[11.5px] leading-relaxed text-slate-300"
          role="status"
          data-testid="upnp-target-hint"
        >
          <Info size={15} className="mt-0.5 shrink-0 text-slate-400" />
          <div>
            {unknownTargets.length > 0 && (
              <div>
                <span className="font-medium text-slate-200">
                  {unknownTargets.length} 条映射的目标不在当前局域网发现列表
                </span>
                （
                {unknownTargets
                  .slice(0, 3)
                  .map((m) => `${m.internal_ip}:${m.internal_port}`)
                  .join('、')}
                {unknownTargets.length > 3 ? ' 等' : ''}
                ）：可能为历史遗留映射或设备已离线/不在网内，已保留显示，不会自动删除。
              </div>
            )}
            {offlineTargets.length > 0 && (
              <div className={unknownTargets.length > 0 ? 'mt-0.5 text-slate-400' : ''}>
                {offlineTargets.length} 条映射的目标设备当前离线（已关联设备但未在线）。
              </div>
            )}
            {mappings.some((m) => m.deletable === false) && (
              <div className={unknownTargets.length + offlineTargets.length > 0 ? 'mt-0.5 text-slate-400' : ''}>
                部分映射的目标不是本机（标记「非本机」）：华为光猫只允许映射指向的设备删除自身条目，删除可能被拒绝，可尝试后按提示到原设备或光猫管理页清理。
              </div>
            )}
          </div>
        </div>
      )}

      {/* Create form */}
      {formOpen && !notFound && !demo && (
        <form
          className="grid grid-cols-2 gap-3 border-b border-white/8 bg-white/[0.02] px-5 py-4 md:grid-cols-12"
          onSubmit={(e) => {
            e.preventDefault()
            setConflict(null)
            submit(false)
          }}
        >
          {prefillDevice && (
            <div className="col-span-2 flex items-center gap-2 rounded-xl border border-cyan-300/20 bg-cyan-400/8 px-3 py-1.5 text-[11.5px] text-cyan-100 md:col-span-12">
              <Router size={13} />
              正在为 <span className="font-medium">{deviceTitle(prefillDevice)}</span>（{prefillDevice.ip || '无 IP'}）添加映射
            </div>
          )}
          <Field label="协议" className="md:col-span-1">
            <select
              value={protocol}
              onChange={(e) => setProtocol(e.target.value as 'TCP' | 'UDP')}
              className="w-full rounded-xl border border-white/10 bg-ink-800 px-2.5 py-2 text-[12.5px] text-slate-200 outline-none focus:border-cyan-300/40"
            >
              <option value="TCP">TCP</option>
              <option value="UDP">UDP</option>
            </select>
          </Field>
          <Field label="外部端口" className="md:col-span-2">
            <input
              value={externalPort}
              onChange={(e) => setExternalPort(e.target.value.replace(/\D/g, '').slice(0, 5))}
              inputMode="numeric"
              placeholder="8080"
              required
              className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-2 font-mono text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
            />
          </Field>
          <Field label="内部端口" className="md:col-span-2">
            <input
              value={internalPort}
              onChange={(e) => setInternalPort(e.target.value.replace(/\D/g, '').slice(0, 5))}
              inputMode="numeric"
              placeholder="80"
              required
              className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-2 font-mono text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
            />
          </Field>
          <Field label="内部 IP" className="md:col-span-2">
            <input
              value={internalIP}
              onChange={(e) => setInternalIP(e.target.value)}
              placeholder="192.168.1.59"
              required
              className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-2 font-mono text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
            />
          </Field>
          <Field label="租约" className="md:col-span-2">
            <select
              value={leaseChoice}
              onChange={(e) => setLeaseChoice(e.target.value)}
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
            <Field label="自定义租约（秒，最大 604800）" className="md:col-span-2">
              <input
                value={customLease}
                onChange={(e) => setCustomLease(e.target.value.replace(/\D/g, '').slice(0, 7))}
                inputMode="numeric"
                placeholder="3600"
                aria-invalid={Boolean(leaseError)}
                className={[
                  'w-full rounded-xl border bg-white/[0.04] px-2.5 py-2 font-mono text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600',
                  leaseError ? 'border-rose-400/50 focus:border-rose-300/60' : 'border-white/10 focus:border-cyan-300/40',
                ].join(' ')}
              />
            </Field>
          )}
          <Field label="关联设备" className={leaseChoice === 'custom' ? 'md:col-span-3' : 'md:col-span-3'}>
            <select
              value={deviceId}
              onChange={(e) => {
                const v = e.target.value === '' ? '' : Number(e.target.value)
                setDeviceId(v)
                const d = devices.find((x) => x.id === v)
                if (d?.ip) setInternalIP(d.ip)
              }}
              className="w-full rounded-xl border border-white/10 bg-ink-800 px-2.5 py-2 text-[12.5px] text-slate-200 outline-none focus:border-cyan-300/40"
            >
              <option value="">不关联</option>
              {devices.map((d) => (
                <option key={d.id} value={d.id}>
                  {deviceTitle(d)} {d.ip ? `（${d.ip}）` : ''}
                </option>
              ))}
            </select>
          </Field>
          <Field label="描述（可选）" className={leaseChoice === 'custom' ? 'md:col-span-4' : 'md:col-span-4'}>
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="例如：NAS 远程访问"
              className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-2 text-[12.5px] text-slate-200 outline-none placeholder:text-slate-600 focus:border-cyan-300/40"
            />
          </Field>
          <div className="col-span-2 flex items-end justify-end gap-2 md:col-span-12">
            <button
              type="submit"
              disabled={!canSubmit || create.isPending}
              className="rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 disabled:cursor-not-allowed disabled:opacity-40"
            >
              {create.isPending ? '提交中…' : '创建映射'}
            </button>
          </div>

          {leaseError && (
            <div className="col-span-2 text-[11px] text-rose-300 md:col-span-12" role="alert">
              {leaseError}
            </div>
          )}

          {formError && (
            <div
              className="col-span-2 flex items-start gap-2 rounded-xl border border-rose-400/30 bg-rose-500/10 px-3 py-2 text-[12px] text-rose-100 md:col-span-12"
              role="alert"
            >
              <XCircle size={14} className="mt-0.5 shrink-0 text-rose-300" />
              {formError}
            </div>
          )}

          {/* 409 conflict -> overwrite confirmation */}
          {conflict && (
            <div
              className="col-span-2 flex flex-col gap-2 rounded-xl border border-amber-300/35 bg-amber-400/10 px-3 py-2.5 text-[12px] text-amber-100 md:col-span-12"
              role="alertdialog"
              aria-label="端口冲突覆盖确认"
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

          <p className="col-span-2 text-[11px] text-slate-500 md:col-span-12">
            端口映射会暴露到公网。请确认内部服务安全（启用认证），不用的映射及时删除。
          </p>
        </form>
      )}

      {/* List */}
      <div className="flex-1 overflow-auto">
        {isLoading && <div className="px-5 py-8 text-[12.5px] text-slate-500">加载中…</div>}
        {!isLoading && !isError && filtered.length === 0 && (
          <div className="flex flex-col items-center gap-2 px-5 py-16 text-slate-500">
            <div className="text-[13px]">暂无端口映射</div>
            <div className="text-[11.5px] text-slate-600">
              {upnpAvailable && !notFound
                ? '点击「新建映射」添加一条，或点击「同步」从路由器重新读取。'
                : '当前无法读取路由器映射。'}
            </div>
          </div>
        )}
        {!isLoading && filtered.length > 0 && (
          <table className="w-full text-left text-[12.5px]">
            <thead className="sticky top-0 z-[1] bg-ink-900/90 text-[10.5px] tracking-wider text-slate-500 uppercase backdrop-blur">
              <tr>
                <th className="px-5 py-2.5 font-medium">协议</th>
                <th className="px-3 py-2.5 font-medium">外部端口</th>
                <th className="px-3 py-2.5 font-medium">内网目标</th>
                <th className="px-3 py-2.5 font-medium">描述 / 设备</th>
                <th className="px-3 py-2.5 font-medium">租约</th>
                <th className="px-3 py-2.5 font-medium">归属</th>
                <th className="px-5 py-2.5 text-right font-medium">操作</th>
              </tr>
            </thead>
            <tbody>
              {filtered.map((m: PortMapping) => {
                const external = isExternal(m)
                const target = resolveTarget(m, devices, interfaceIp)
                const device = target.kind === 'device' ? target.device : undefined
                const busy = remove.isPending || renew.isPending || sync.isPending
                return (
                  <tr
                    key={m.id}
                    className="border-t border-white/5 hover:bg-white/[0.03]"
                    data-mapping-id={m.id}
                    data-target-state={target.kind === 'device' ? (target.online ? 'online' : 'offline') : target.kind}
                  >
                    <td className="px-5 py-3">
                      <span
                        className={[
                          'rounded-md px-1.5 py-0.5 font-mono text-[10.5px] font-semibold',
                          m.protocol === 'TCP' ? 'bg-sky-400/15 text-sky-300' : 'bg-violet-400/15 text-violet-300',
                        ].join(' ')}
                      >
                        {m.protocol}
                      </span>
                    </td>
                    <td className="px-3 py-3 font-mono text-slate-200">{m.external_port}</td>
                    <td className="px-3 py-3">
                      <div className="font-mono text-slate-300">
                        {m.internal_ip}:{m.internal_port}
                      </div>
                      {target.kind === 'unknown' && (
                        <span
                          className="mt-1 inline-flex items-center gap-1 rounded-full border border-slate-400/30 bg-slate-400/10 px-2 py-0.5 text-[10px] text-slate-300"
                          title={`内网目标 ${m.internal_ip} 不在当前局域网设备发现列表${m.device_id == null ? '，且未关联任何设备' : ''}。可能为历史遗留映射，或目标设备当前离线/不在网内；不会自动删除。${m.deletable === false ? '\n该目标也不是本机：华为光猫等只允许映射指向的设备删除自身条目，删除可能被拒绝。' : ''}`}
                        >
                          <HelpCircle size={10} className="shrink-0 text-slate-400" />
                          目标不在局域网 / 未发现（可能为历史映射）
                          {m.deletable === false && <span className="text-slate-500">· 非本机，删除可能被拒</span>}
                        </span>
                      )}
                      {target.kind === 'device' && !target.online && (
                        <span
                          className="mt-1 inline-flex items-center gap-1 rounded-full border border-amber-300/30 bg-amber-400/10 px-2 py-0.5 text-[10px] text-amber-200"
                          title={`已关联设备 ${deviceTitle(target.device)}，但该设备当前不在线`}
                        >
                          <WifiOff size={10} className="shrink-0" />
                          目标离线
                        </span>
                      )}
                      {target.kind === 'host' && (
                        <span
                          className="mt-1 inline-flex items-center gap-1 rounded-full border border-cyan-300/25 bg-cyan-400/10 px-2 py-0.5 text-[10px] text-cyan-200"
                          title={`内网目标 ${m.internal_ip} 是 LANtern 宿主机本机网卡地址（未作为设备条目出现）`}
                        >
                          本机（LANtern 宿主机）
                        </span>
                      )}
                      {m.deletable === false && target.kind !== 'unknown' && (
                        <span
                          className="mt-1 inline-flex items-center gap-1 rounded-full border border-slate-400/25 bg-white/[0.03] px-2 py-0.5 text-[10px] text-slate-400"
                          title="该映射的目标不是 LANtern 本机；华为光猫等只允许映射指向的设备删除自身条目，删除可能被路由拒绝（可尝试，被拒后请到原设备或光猫管理页清理）"
                        >
                          非本机目标，光猫可能拒绝删除
                        </span>
                      )}
                    </td>
                    <td className="px-3 py-3 text-slate-300">
                      <div className="truncate" title={m.description || m.name || undefined}>
                        {m.name || m.description || '—'}
                      </div>
                      <div className="flex flex-wrap items-center gap-x-2 truncate text-[10.5px] text-slate-500">
                        {device && <span className="truncate">{deviceTitle(device)}</span>}
                        {m.present === false && (
                          <span
                            className="rounded bg-amber-400/12 px-1.5 py-px text-[9.5px] text-amber-200"
                            title="自有台账中存在，但路由器上当前缺失（等待自动重建 / 表满时无法重建）"
                          >
                            路由器上缺失
                          </span>
                        )}
                      </div>
                    </td>
                    <td className="px-3 py-3 text-[11.5px] text-slate-400">
                      <div>{formatLease(m.lease_duration)}</div>
                      {(m.lease_remaining != null || (m.lease_duration > 0 && m.updated_at > 0)) && (
                        <div className="text-[10.5px] text-slate-600">
                          {formatLeaseRemaining(m.lease_duration, m.lease_remaining, m.updated_at)}
                        </div>
                      )}
                    </td>
                    <td className="px-3 py-3">
                      {external ? (
                        <span
                          className="inline-flex items-center gap-1 rounded-full border border-amber-300/35 bg-amber-400/12 px-2 py-0.5 text-[10.5px] text-amber-200"
                          title="不是 LANtern 创建的映射（如 Tailscale / ZeroTier），删除需二次确认并强制删除"
                        >
                          <AlertTriangle size={10} /> 外部创建
                        </span>
                      ) : (
                        <span className="inline-flex items-center gap-1 rounded-full bg-cyan-400/12 px-2 py-0.5 text-[10.5px] text-cyan-200">
                          <CheckCircle2 size={10} /> 自有
                        </span>
                      )}
                      <div className="mt-1 font-mono text-[10px] text-slate-600" title={`id ${m.id}${m.description ? ` · 描述 ${m.description}` : ''}`}>
                        来源 {m.source || '—'}
                        {typeof m.owned === 'boolean' && m.source && m.owned !== (m.source === 'lantern') ? ` · ${m.owned ? 'owned' : 'external'}` : ''}
                      </div>
                    </td>
                    <td className="px-5 py-3">
                      <div className="flex items-center justify-end gap-1">
                        {!external && (m.lease_duration ?? 0) > 0 && upnpAvailable && !notFound && (
                          <button
                            type="button"
                            onClick={() => renew.mutate(m.id)}
                            disabled={busy || demo || routerDegraded || m.present === false}
                            className="rounded-lg p-1.5 text-slate-500 transition-colors hover:bg-cyan-400/12 hover:text-cyan-200 disabled:cursor-not-allowed disabled:opacity-40"
                            title={
                              routerDegraded
                                ? '映射表已满 / 写入失败，无法续期'
                                : m.present === false
                                  ? '路由器上不存在该映射，无法续期'
                                  : '续期（重置租约）'
                            }
                            aria-label="续期"
                          >
                            <RotateCw size={14} className={renew.isPending ? 'animate-spin' : ''} />
                          </button>
                        )}
                        <button
                          type="button"
                          onClick={() => void handleDelete(m)}
                          disabled={busy || demo || !upnpAvailable || notFound}
                          className="rounded-lg p-1.5 text-slate-500 transition-colors hover:bg-rose-500/15 hover:text-rose-300 disabled:cursor-not-allowed disabled:opacity-40"
                          title={
                            demo || notFound || !upnpAvailable
                              ? 'UPnP 不可用，无法删除'
                              : external
                                ? `强制删除外部映射（需二次确认）${m.deletable === false ? '；非本机目标，路由器可能拒绝' : ''}`
                                : m.present === false
                                  ? '路由器上已缺失，删除可清理台账记录'
                                  : m.deletable === false
                                    ? '删除映射（非本机目标，路由器可能拒绝）'
                                    : '删除映射'
                          }
                          aria-label={external ? '强制删除外部映射' : '删除映射'}
                        >
                          <Trash2 size={14} />
                        </button>
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
      </div>

      {/* Footer hint when demo / degraded */}
      {demo && (
        <div className="border-t border-white/8 px-5 py-2.5 text-[11px] text-amber-200/80">
          <ServerCog size={12} className="mr-1 inline" />
          当前为演示模式（后端不可达），列表与操作均为只读占位。
          <button type="button" onClick={() => toast.push('请确认后端已在 18080 运行', 'info')} className="ml-2 underline hover:text-amber-100">
            为什么？
          </button>
        </div>
      )}
    </div>
  )
}

function RouterStrip({
  router,
  used,
  capacity,
  lastSyncDate,
  upnpAvailable,
  upnpReason,
  routerDegraded,
  degradedReason,
  notFound,
  serverError,
  demo,
  errorMessage,
}: {
  router?: RouterStatus
  used: number
  capacity: number
  lastSyncDate: Date | null
  upnpAvailable: boolean
  upnpReason?: string
  routerDegraded: boolean
  degradedReason: string
  notFound: boolean
  serverError: boolean
  demo: boolean
  errorMessage?: string
}) {
  const pct = Math.min(100, Math.round((used / Math.max(1, capacity)) * 100))
  if (notFound) {
    return (
      <div className="flex flex-wrap items-center gap-3 border-b border-white/8 px-5 py-2.5 text-[11.5px] text-slate-500">
        <span className="flex items-center gap-1.5">
          <Router size={13} /> 路由器：<span className="text-amber-300">未连接（接口缺失）</span>
        </span>
      </div>
    )
  }
  if (demo || serverError) {
    return (
      <div className="flex flex-wrap items-center gap-3 border-b border-white/8 px-5 py-2.5 text-[11.5px] text-slate-500">
        <span className="flex items-center gap-1.5">
          <Router size={13} /> 路由器：<span className="text-amber-300">{demo ? '演示模式' : '状态未知'}</span>
        </span>
        {errorMessage && <span className="truncate text-slate-600">{errorMessage}</span>}
      </div>
    )
  }
  return (
    <div className="flex flex-wrap items-center gap-x-5 gap-y-1.5 border-b border-white/8 bg-white/[0.015] px-5 py-2.5 text-[11.5px]">
      <span className="flex items-center gap-1.5 text-slate-300">
        <Router size={13} className={upnpAvailable ? 'text-cyan-300' : 'text-amber-300'} />
        {router?.name ? <span className="font-medium text-slate-200">{router.name}</span> : null}
        路由器：
        {upnpAvailable ? (
          routerDegraded ? (
            <span className="text-amber-300" title={degradedReason}>
              只读降级{degradedReason ? `（${degradedReason}）` : ''}
            </span>
          ) : (
            <span className="text-emerald-300">UPnP 可用</span>
          )
        ) : (
          <span className="text-amber-300" title={upnpReason}>
            不可用{upnpReason ? `（${upnpReason}）` : ''}
          </span>
        )}
      </span>
      {router?.control_url && (
        <span className="flex min-w-0 items-center gap-1.5 text-slate-500" title={router.control_url}>
          <Globe size={12} className="shrink-0" />
          <span className="max-w-[240px] truncate font-mono text-[10.5px] text-slate-400">{router.control_url}</span>
        </span>
      )}
      <span className="flex items-center gap-2 text-slate-400">
        已用 <span className="font-mono text-slate-200">{used}</span> / {capacity}
        <span className="relative h-1.5 w-20 overflow-hidden rounded-full bg-white/10">
          <span
            className={`absolute inset-y-0 left-0 rounded-full ${routerDegraded || pct >= 90 ? 'bg-rose-400' : pct >= 70 ? 'bg-amber-400' : 'bg-cyan-400'}`}
            style={{ width: `${pct}%` }}
          />
        </span>
        {routerDegraded && (
          <span
            className="inline-flex items-center gap-1 rounded-full border border-amber-300/35 bg-amber-400/12 px-2 py-0.5 text-[10px] text-amber-200"
            title={degradedReason || '映射表已满 / 写入失败：只读展示 + 自有映射保活'}
          >
            <AlertTriangle size={10} /> 表满只读降级
          </span>
        )}
      </span>
      <span
        className="flex items-center gap-1.5 text-slate-500"
        title={lastSyncDate ? lastSyncDate.toLocaleString('zh-CN', { hour12: false }) : undefined}
      >
        <Clock size={12} />
        {lastSyncDate ? `最近同步 ${relativeFromDate(lastSyncDate)}` : '尚未同步'}
      </span>
      {router?.last_error && (
        <span className="flex items-center gap-1 text-rose-300" title={router.last_error}>
          <XCircle size={12} /> {router.last_error}
        </span>
      )}
    </div>
  )
}

function Field({
  label,
  className,
  children,
}: {
  label: string
  className?: string
  children: React.ReactNode
}) {
  return (
    <label className={`block ${className ?? ''}`}>
      <span className="mb-1 block text-[10.5px] text-slate-500">{label}</span>
      {children}
    </label>
  )
}
