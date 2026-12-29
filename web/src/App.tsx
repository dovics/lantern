import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { AnimatePresence, motion } from 'framer-motion'
import type {
  Device,
  DeviceEventPayload,
  DeviceType,
  LanternEvent,
  NotificationEventPayload,
  NotificationItem,
  PublicIpEventPayload,
  ScanEventPayload,
  ScanStatus,
  SecurityEventPayload,
  UpnpEventPayload,
} from './api/types'
import { ApiError, downloadDevicesExport, setOnUnauthorized, triggerScan, updateDevice, wakeOnLan } from './api/client'
import { authLogout, fetchAuthStatus, isNotImplemented } from './api/ssh'
import { LoginView } from './components/LoginView'
import { SshView, type SshRequest } from './components/SshView'
import { DeviceListView } from './components/DeviceListView'
import { DegradedBanner } from './components/DegradedBanner'
import { HistoryDrawer } from './components/HistoryDrawer'
import { HealthView } from './components/HealthView'
import { Ipv6View } from './components/Ipv6View'
import { ServicesView } from './components/ServicesView'
import { SecurityView } from './components/SecurityView'
import { WebhooksView } from './components/WebhooksView'
import { NavProvider, type NotificationTarget, useNav } from './components/NavContext'
import { NotificationBell } from './components/NotificationBell'
import { PortMappingsView } from './components/PortMappingsView'
import { RenameDialog } from './components/RenameDialog'
import { SettingsView } from './components/SettingsView'
import { Sidebar, type ViewKey } from './components/Sidebar'
import { TopBar } from './components/TopBar'
import { TopologyView } from './components/TopologyView'
import { useToast } from './components/Toast'
import {
  queryKeys,
  useDeviceMergesQuery,
  useDevicesQuery,
  useHealthQuery,
  useNotificationsQuery,
  useScanStatusQuery,
  useSettingsQuery,
  useSystemQuery,
} from './hooks/queries'
import { useLanternEvents, type SseStatus } from './hooks/useLanternEvents'
import type { LayoutMode } from './lib/layout'
import { deviceTitle, isSelf, isTailnet } from './lib/deviceMeta'
import { buildDeviceGroups } from './lib/deviceGroups'
import { MOCK_DEVICES } from './lib/mock'

function readBoolSetting(settings: Record<string, string> | undefined, key: string): boolean {
  const v = settings?.[key]
  if (v === undefined) return true
  return v === 'true' || v === '1' || v === 'on'
}

export default function App() {
  return <AuthGate />
}

type AuthState = 'loading' | 'setup' | 'login' | 'unlock' | 'ok'

function AuthGate() {
  const [auth, setAuth] = useState<AuthState>('loading')
  const [authError, setAuthError] = useState<string | null>(null)

  const check = useCallback(async () => {
    setAuthError(null)
    try {
      const st = await fetchAuthStatus()
      if (st.setup_required) setAuth('setup')
      else if (!st.authenticated) setAuth('login')
      else if (!st.unlocked) setAuth('unlock')
      else setAuth('ok')
    } catch (err) {
      if (isNotImplemented(err)) {
        // Old backend without /api/auth — keep legacy behaviour.
        setAuth('ok')
        return
      }
      if (err instanceof ApiError && err.status === 401) {
        setAuth('login')
        return
      }
      setAuthError(err instanceof Error ? err.message : '无法检查登录状态')
    }
  }, [])

  useEffect(() => {
    void check()
  }, [check])

  useEffect(() => {
    setOnUnauthorized(() => setAuth('login'))
    return () => setOnUnauthorized(null)
  }, [])

  const handleLogout = useCallback(async () => {
    try {
      await authLogout()
    } catch {
      /* ignore */
    }
    setAuth('login')
  }, [])

  if (auth === 'loading') {
    return (
      <div className="flex h-full items-center justify-center p-6 text-[12.5px] text-slate-400" data-testid="auth-loading">
        {authError ? (
          <div className="glass flex flex-col items-center gap-3 rounded-2xl p-5">
            <div className="text-rose-300">{authError}</div>
            <button type="button" className="rounded-xl border border-white/10 bg-white/[0.04] px-3 py-1.5 text-slate-200" onClick={() => void check()}>
              重试
            </button>
          </div>
        ) : (
          '正在检查登录状态…'
        )}
      </div>
    )
  }
  if (auth === 'setup' || auth === 'login') {
    return (
      <div className="flex h-full min-h-screen items-center justify-center p-3">
        <LoginView
          mode={auth}
          onDone={() => setAuth('ok')}
        />
      </div>
    )
  }
  return (
    <>
      <AppShell onLogout={() => void handleLogout()} onAuthLost={() => setAuth('login')} />
      {auth === 'unlock' && (
        <LoginView
          mode="unlock"
          asDialog
          onCancel={() => setAuth('ok')}
          onDone={(st) => {
            setAuth(st.unlocked ? 'ok' : 'unlock')
          }}
        />
      )}
    </>
  )
}

function AppShell({ onLogout, onAuthLost }: { onLogout: () => void; onAuthLost: () => void }) {
  const [view, setView] = useState<ViewKey>('topology')
  const [focusRequest, setFocusRequest] = useState<{ deviceId: number; key: number } | null>(null)
  const [sshRequest, setSshRequest] = useState<SshRequest | null>(null)
  const [sshVisited, setSshVisited] = useState(false)
  const sshSeq = useRef(0)
  const focusSeq = useRef(0)

  const openSsh = useCallback(
    (req: Omit<SshRequest, 'key'>) => {
      setSshRequest({ ...req, key: ++sshSeq.current })
      setSshVisited(true)
      setView('ssh')
    },
    [],
  )
  useEffect(() => {
    if (view === 'ssh') setSshVisited(true)
  }, [view])
  const clearSshRequest = useCallback((key: number) => {
    setSshRequest((cur) => (cur && cur.key === key ? null : cur))
  }, [])

  const openDevice = useCallback((t: NotificationTarget) => {
    if (t.view) {
      setView(t.view)
      if (t.view !== 'topology') setFocusRequest(null)
    }
    if (t.deviceId != null) setFocusRequest({ deviceId: t.deviceId, key: ++focusSeq.current })
  }, [])

  // A focus request is one-shot: TopologyView clears it once consumed.
  const clearFocusRequest = useCallback((key: number) => {
    setFocusRequest((cur) => (cur && cur.key === key ? null : cur))
  }, [])

  // Leaving the topology view abandons any pending focus request.
  const changeView = useCallback((v: ViewKey) => {
    setView(v)
    if (v !== 'topology') setFocusRequest(null)
  }, [])

  return (
    <NavProvider onOpenDevice={openDevice}>
      <AppInner
        view={view}
        setView={changeView}
        focusRequest={focusRequest}
        onFocusHandled={clearFocusRequest}
        sshRequest={sshRequest}
        sshVisited={sshVisited}
        onSshHandled={clearSshRequest}
        openSsh={openSsh}
        onLogout={onLogout}
        onAuthLost={onAuthLost}
      />
    </NavProvider>
  )
}

function AppInner({
  view,
  setView,
  focusRequest,
  onFocusHandled,
  sshRequest,
  sshVisited,
  onSshHandled,
  openSsh,
  onLogout,
  onAuthLost,
}: {
  view: ViewKey
  setView: (v: ViewKey) => void
  focusRequest: { deviceId: number; key: number } | null
  onFocusHandled: (key: number) => void
  sshRequest: SshRequest | null
  sshVisited: boolean
  onSshHandled: (key: number) => void
  openSsh: (req: Omit<SshRequest, 'key'>) => void
  onLogout: () => void
  onAuthLost: () => void
}) {
  const toast = useToast()
  const nav = useNav()
  const queryClient = useQueryClient()

  const [layoutMode, setLayoutMode] = useState<LayoutMode>('radial')
  const [renameTarget, setRenameTarget] = useState<Device | null>(null)
  const [historyTarget, setHistoryTarget] = useState<Device | null>(null)
  const [prefillDevice, setPrefillDevice] = useState<Device | null>(null)
  const [localPatch, setLocalPatch] = useState<Record<number, { name: string; note: string; type: DeviceType }>>({})
  const [liveUnread, setLiveUnread] = useState(0)
  const [liveNotifications, setLiveNotifications] = useState<NotificationItem[]>([])
  const [sseStatus, setSseStatus] = useState<SseStatus>('connecting')
  const [pulseKeys, setPulseKeys] = useState<Record<number, number>>({})
  const [scanPatch, setScanPatch] = useState<Partial<ScanStatus> | null>(null)
  const [scanBusy, setScanBusy] = useState(false)
  const [publicIpFlash, setPublicIpFlash] = useState(false)
  const publicIpPrev = useRef<string | undefined>(undefined)
  void nav

  const devicesQuery = useDevicesQuery()
  const healthQuery = useHealthQuery()
  const systemQuery = useSystemQuery()
  const scanQuery = useScanStatusQuery()
  const notificationsQuery = useNotificationsQuery()
  const settingsQuery = useSettingsQuery()

  // Backend unreachable (network error, status 0) = demo fallback (mock).
  // An empty device list from a reachable backend is a REAL empty state.
  const demo = devicesQuery.isError && devicesQuery.error instanceof ApiError && devicesQuery.error.status === 0
  const rawDevices = useMemo<Device[]>(() => {
    if (demo) return MOCK_DEVICES
    return devicesQuery.data ?? []
  }, [demo, devicesQuery.data])
  const empty = !demo && !devicesQuery.isLoading && !devicesQuery.isError && rawDevices.length === 0
  const loading = devicesQuery.isLoading && !demo
  const loadError =
    devicesQuery.isError && !demo
      ? devicesQuery.error instanceof Error
        ? devicesQuery.error.message
        : '无法读取设备列表'
      : null

  const devices = useMemo(
    () =>
      rawDevices.map((d) => {
        const patch = localPatch[d.id]
        return patch ? { ...d, name: patch.name, note: patch.note, type: patch.type } : d
      }),
    [rawDevices, localPatch],
  )

  const settings = settingsQuery.data

  // --- effective scan status: live SSE patch over polled data ---
  const baseScan: ScanStatus | undefined = scanQuery.data ?? systemQuery.data?.scan ?? healthQuery.data?.scan
  const scan: ScanStatus | undefined = useMemo(() => {
    if (!baseScan && !scanPatch) return undefined
    return {
      running: false,
      last_found: 0,
      last_new: 0,
      probe_interval_sec: 0,
      ...(baseScan ?? {}),
      ...(scanPatch ?? {}),
    }
  }, [baseScan, scanPatch])

  const capabilities = systemQuery.data?.capabilities ?? healthQuery.data?.capabilities
  const degraded = systemQuery.data?.degraded ?? healthQuery.data?.degraded ?? capabilities?.degraded ?? false

  const publicIp = systemQuery.data?.network?.public_ip || systemQuery.data?.public_ip || undefined
  const publicIpSince =
    systemQuery.data?.network?.public_ip_since || systemQuery.data?.upnp?.public_ip_since || undefined

  // Flash the public IP chip when a new IP arrives.
  useEffect(() => {
    if (!publicIp) return
    if (publicIpPrev.current && publicIpPrev.current !== publicIp) {
      setPublicIpFlash(true)
      window.setTimeout(() => setPublicIpFlash(false), 6000)
    }
    publicIpPrev.current = publicIp
  }, [publicIp])

  // --- SSE ---
  const onEvent = useCallback(
    (ev: LanternEvent) => {
      if (ev.type === 'notification') {
        const payload = ev.payload as NotificationEventPayload | undefined
        if (!payload || typeof payload !== 'object') return
        if ('read_all' in payload && payload.read_all !== undefined) {
          setLiveNotifications([])
          return
        }
        if ('read_id' in payload && payload.read_id !== undefined) return
        const n = payload as NotificationItem
        if (typeof n.id !== 'number' || !n.title) return
        setLiveNotifications((prev) => [n, ...prev.filter((x) => x.id !== n.id)].slice(0, 20))
        setLiveUnread((u) => u + 1)
        const allowed =
          n.kind === 'new_device'
            ? readBoolSetting(settings, 'notify.new_device')
            : n.kind === 'public_ip'
              ? readBoolSetting(settings, 'notify.public_ip')
              : n.kind === 'upnp'
                ? readBoolSetting(settings, 'notify.upnp')
                : true
        if (allowed) {
          toast.push(n.body ? `${n.title}：${n.body}` : n.title, 'info')
        }
        return
      }
      if (ev.type === 'device') {
        const payload = ev.payload as DeviceEventPayload | undefined
        if (!payload) return
        if (payload.deleted_id != null) {
          const deleted = payload.deleted_id
          setLocalPatch((prev) => {
            const next = { ...prev }
            delete next[deleted]
            return next
          })
          return
        }
        const d = payload.device
        if (d && typeof d.id === 'number') {
          setPulseKeys((prev) => ({ ...prev, [d.id]: (prev[d.id] ?? 0) + 1 }))
          if (payload.reason === 'online' || payload.reason === 'offline') {
            if (readBoolSetting(settings, 'notify.device_status')) {
              toast.push(`设备${payload.reason === 'online' ? '上线' : '离线'}：${deviceTitle(d)}`, 'info')
            }
          } else if (payload.reason === 'create') {
            toast.push(`发现新设备：${deviceTitle(d)}（${d.ip || d.mac}）`, 'success')
          }
        }
        return
      }
      if (ev.type === 'scan') {
        const p = (ev.payload ?? {}) as ScanEventPayload
        if (!p || typeof p !== 'object') return
        setScanPatch((prev) => {
          const next: Partial<ScanStatus> = { ...(prev ?? {}) }
          if (p.running !== undefined) next.running = p.running
          if (p.phase !== undefined) next.phase = p.phase
          if (p.scan_id !== undefined) next.scan_id = p.scan_id
          if (p.trigger !== undefined) next.trigger = p.trigger
          if (p.found !== undefined) next.last_found = p.found
          if (p.new !== undefined) next.last_new = p.new
          if (p.duration_ms !== undefined) next.last_duration_ms = p.duration_ms
          if (p.running === true) {
            next.started_at = new Date().toISOString()
            next.last_error = undefined
          }
          if (p.running === false) {
            next.finished_at = new Date().toISOString()
            next.last_scan_at = new Date().toISOString()
          }
          return next
        })
        if (p.running === false) {
          void queryClient.invalidateQueries({ queryKey: queryKeys.scan })
          void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
          if (p.found !== undefined) {
            toast.push(
              `扫描完成：发现 ${p.found} 台${p.new ? `，新增 ${p.new} 台` : ''}${p.duration_ms ? ` · ${(p.duration_ms / 1000).toFixed(1)}s` : ''}`,
              p.new ? 'success' : 'info',
            )
          }
        } else if (p.running === true && p.trigger === 'manual' && p.phase === 'neighbor' && p.scan_id) {
          toast.push(`手动扫描已开始（#${p.scan_id}）`, 'info')
        }
        return
      }
      if (ev.type === 'public_ip') {
        const p = (ev.payload ?? {}) as PublicIpEventPayload
        if (p.ip) {
          setPublicIpFlash(true)
          window.setTimeout(() => setPublicIpFlash(false), 6000)
          if (readBoolSetting(settings, 'notify.public_ip')) {
            toast.push(p.prev_ip ? `公网 IP 变化：${p.prev_ip} → ${p.ip}` : `公网 IP：${p.ip}`, 'warn')
          }
        }
        void queryClient.invalidateQueries({ queryKey: queryKeys.system })
        void queryClient.invalidateQueries({ queryKey: queryKeys.health })
        void queryClient.invalidateQueries({ queryKey: queryKeys.notifications })
        return
      }
      if (ev.type === 'upnp') {
        // Backend broadcasts on mapping create/update/overwrite/delete/rebuild.
        // The backend also writes a `upnp` notification for user-visible events;
        // here we only refresh caches and toast for automatic rebuilds (which
        // may happen while the user is not on the UPnP page).
        const p = (ev.payload ?? {}) as UpnpEventPayload
        void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
        void queryClient.invalidateQueries({ queryKey: queryKeys.system })
        void queryClient.invalidateQueries({ queryKey: queryKeys.health })
        if (p.action === 'rebuilt' && (p.count ?? 0) > 0 && readBoolSetting(settings, 'notify.upnp')) {
          toast.push(`UPnP 已自动重建 ${p.count} 条端口映射`, 'success')
        }
        return
      }
      if (ev.type === 'security') {
        // Backend payload: ARP events {id,kind,severity,ip,mac,title,detail,meta,ts,at};
        // exposure_risk_changed {kind,severity,title,detail,prev_risk,risk,score,at,ts}.
        const p = (ev.payload ?? {}) as SecurityEventPayload
        void queryClient.invalidateQueries({ queryKey: queryKeys.securityStatus })
        void queryClient.invalidateQueries({ queryKey: ['security-events'] })
        const kind = String(p.kind || '')
        const isExposure = kind === 'exposure_risk_changed' || p.risk != null || p.prev_risk != null
        if (isExposure) {
          void queryClient.invalidateQueries({ queryKey: queryKeys.exposure })
        }
        void queryClient.invalidateQueries({ queryKey: queryKeys.system })
        const sev = String(p.severity || '').toLowerCase()
        const risk = String(p.risk || '').toLowerCase()
        const high = sev === 'high' || risk === 'high'
        const label = p.title || p.detail || p.event?.detail || kind || '安全事件'
        if (isExposure) {
          toast.push(p.title ? label : `公网暴露风险变化：${p.prev_risk ?? '?'} → ${p.risk ?? '?'}`, high ? 'warn' : 'info')
        } else if (high) {
          toast.push(`安全告警：${label}`, 'warn')
        } else if (sev || kind) {
          toast.push(`安全事件：${label}`, 'info')
        }
        return
      }
      if (ev.type === 'webhook') {
        void queryClient.invalidateQueries({ queryKey: queryKeys.webhooks })
        return
      }
      if (ev.type === 'hello') {
        // After a (re)connect, re-sync everything the stream may have missed.
        void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
        void queryClient.invalidateQueries({ queryKey: queryKeys.scan })
        void queryClient.invalidateQueries({ queryKey: queryKeys.system })
        void queryClient.invalidateQueries({ queryKey: queryKeys.notifications })
        void queryClient.invalidateQueries({ queryKey: queryKeys.health })
        void queryClient.invalidateQueries({ queryKey: queryKeys.portMappings })
        void queryClient.invalidateQueries({ queryKey: queryKeys.services })
        void queryClient.invalidateQueries({ queryKey: queryKeys.healthTargets })
        void queryClient.invalidateQueries({ queryKey: ['health-summary'] })
        void queryClient.invalidateQueries({ queryKey: ['health-series'] })
        void queryClient.invalidateQueries({ queryKey: ['dns-metrics'] })
        void queryClient.invalidateQueries({ queryKey: ['speed-metrics'] })
        void queryClient.invalidateQueries({ queryKey: queryKeys.ipv6 })
        void queryClient.invalidateQueries({ queryKey: queryKeys.securityStatus })
        void queryClient.invalidateQueries({ queryKey: ['security-events'] })
        void queryClient.invalidateQueries({ queryKey: queryKeys.exposure })
        void queryClient.invalidateQueries({ queryKey: queryKeys.webhooks })
        void queryClient.invalidateQueries({ queryKey: queryKeys.deviceLinks })
        void queryClient.invalidateQueries({ queryKey: queryKeys.deviceMerges })
      }
    },
    [queryClient, settings, toast],
  )

  useLanternEvents({ onEvent, onStatus: setSseStatus, onAuthLost })

  // Clear SSE-bumped unread count once the notification query refetches.
  useEffect(() => {
    setLiveUnread(0)
    setLiveNotifications([])
  }, [notificationsQuery.dataUpdatedAt])

  // Clear stale scan patch once the server poll agrees (not running anymore).
  useEffect(() => {
    if (scanPatch && scanQuery.data && scanPatch.running === false && scanQuery.data.running === false) {
      setScanPatch(null)
    }
  }, [scanPatch, scanQuery.data])

  // --- actions ---
  const renameMutation = useMutation({
    mutationFn: ({ id, patch }: { id: number; patch: { name: string; note: string; type: DeviceType } }) =>
      updateDevice(id, patch),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: queryKeys.devices }),
  })

  const handleCopy = useCallback(
    async (text: string, label: string) => {
      if (!text) return
      try {
        await navigator.clipboard.writeText(text)
        toast.push(`已复制 ${label}：${text}`, 'success')
      } catch {
        toast.push(`${label}：${text}（浏览器禁止访问剪贴板，请手动复制）`, 'warn')
      }
    },
    [toast],
  )

  const handleWake = useCallback(
    async (device: Device) => {
      if (isSelf(device)) {
        toast.push('本机设备不支持 Wake-on-LAN', 'warn')
        return
      }
      if (isTailnet(device)) {
        toast.push('Wake-on-LAN 仅支持局域网设备（Tailscale / tailnet 节点不支持）', 'warn')
        return
      }
      if (demo) {
        toast.push('演示模式：无法发送真实 Wake-on-LAN 魔术包', 'warn')
        return
      }
      try {
        const res = await wakeOnLan(device.id)
        if (res.ok) {
          const targets = res.targets ?? res.broadcast ?? []
          toast.push(
            `已发送 Wake-on-LAN 魔术包 → ${device.mac}${targets.length ? `（广播 ${targets.join('、')}）` : ''}`,
            'success',
          )
          void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
        } else {
          toast.push(`Wake-on-LAN 失败：${res.error ?? '未知错误'}`, 'warn')
        }
      } catch (err) {
        const detail = err instanceof Error ? err.message : '未知错误'
        toast.push(`Wake-on-LAN 失败：${deviceTitle(device)}（${detail}）`, 'warn')
      }
    },
    [demo, queryClient, toast],
  )

  // Quick WOL / history actions from node hover buttons.
  useEffect(() => {
    const onWolEvent = (e: Event) => {
      const d = (e as CustomEvent<Device>).detail
      if (d) void handleWake(d)
    }
    const onHistoryEvent = (e: Event) => {
      const d = (e as CustomEvent<Device>).detail
      if (d) setHistoryTarget(d)
    }
    window.addEventListener('lantern:wol', onWolEvent)
    window.addEventListener('lantern:history', onHistoryEvent)
    return () => {
      window.removeEventListener('lantern:wol', onWolEvent)
      window.removeEventListener('lantern:history', onHistoryEvent)
    }
  }, [handleWake])

  const handleSetType = useCallback(
    async (device: Device, type: DeviceType) => {
      if (device.type === type) return
      if (demo) {
        setLocalPatch((prev) => ({
          ...prev,
          [device.id]: {
            name: prev[device.id]?.name ?? device.name,
            note: prev[device.id]?.note ?? device.note,
            type,
          },
        }))
        toast.push(`演示模式：已在本地修改 ${deviceTitle(device)} 类型为 ${type}`, 'warn')
        return
      }
      try {
        await renameMutation.mutateAsync({ id: device.id, patch: { name: device.name, note: device.note, type } })
        toast.push(`已将 ${deviceTitle(device)} 类型设为「${type}」并固定`, 'success')
      } catch (err) {
        toast.push(`修改类型失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
      }
    },
    [demo, renameMutation, toast],
  )

  const handleAddPortMapping = useCallback((device: Device) => {
    setPrefillDevice(device)
    setView('upnp')
  }, [setView])

  // Leaving the UPnP tab clears the one-shot prefill so the form starts fresh
  // next time.
  useEffect(() => {
    if (view !== 'upnp' && prefillDevice) setPrefillDevice(null)
  }, [view, prefillDevice])

  const handleRefreshScan = useCallback(async () => {
    if (demo) {
      toast.push('演示模式：无法触发真实扫描', 'warn')
      return
    }
    setScanBusy(true)
    try {
      const res = await triggerScan()
      if (res.scan_id) {
        setScanPatch({
          running: true,
          scan_id: res.scan_id,
          phase: 'neighbor',
          trigger: 'manual',
          started_at: new Date().toISOString(),
        })
      }
      const st = res.status
      toast.push(
        res.accepted === false
          ? '已有扫描在进行中，已排队一次'
          : `手动扫描已开始${res.scan_id ? `（#${res.scan_id}）` : ''}${st?.probe_interval_sec ? ` · 探活间隔 ${st.probe_interval_sec}s` : ''}`,
        'info',
      )
      void queryClient.invalidateQueries({ queryKey: queryKeys.scan })
    } catch (err) {
      const detail = err instanceof Error ? err.message : '未知错误'
      toast.push(`无法触发扫描：${detail}`, 'warn')
    } finally {
      window.setTimeout(() => setScanBusy(false), 400)
    }
  }, [demo, queryClient, toast])

  const handleExport = useCallback(
    async (format: 'csv' | 'json') => {
      try {
        const count = await downloadDevicesExport(format, demo ? devices : undefined)
        toast.push(`已导出 ${count} 台设备为 ${format.toUpperCase()}`, 'success')
      } catch (err) {
        toast.push(`导出失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
      }
    },
    [demo, devices, toast],
  )

  const handleSaveRename = useCallback(
    async (device: Device, patch: { name: string; note: string; type: DeviceType }) => {
      if (demo) {
        setLocalPatch((prev) => ({ ...prev, [device.id]: patch }))
        setRenameTarget(null)
        toast.push('演示模式：修改仅保存在当前页面', 'warn')
        return
      }
      try {
        await renameMutation.mutateAsync({ id: device.id, patch })
        setRenameTarget(null)
        toast.push(`已更新 ${patch.name || device.hostname || device.ip}`, 'success')
      } catch (err) {
        toast.push(`保存失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
      }
    },
    [demo, renameMutation, toast],
  )

  // Unified device counts: merged groups (random MAC duplicates + linked
  // tailnet records) count as one device, matching the list/topology view model.
  const deviceMergesQuery = useDeviceMergesQuery()
  const deviceGroups = useMemo(
    () => buildDeviceGroups(devices, deviceMergesQuery.data?.merges ?? []),
    [devices, deviceMergesQuery.data],
  )
  const mergedOnlineCount = deviceGroups.filter((g) => g.anyOnline).length
  const mergedTotalCount = deviceGroups.length
  const prefillKey = prefillDevice?.id ?? 'none'

  // If the device list stops being demo data, clear optimistic patches.
  const prevDemo = useRef(demo)
  useEffect(() => {
    if (prevDemo.current !== demo) {
      prevDemo.current = demo
      setLocalPatch({})
    }
  }, [demo])

  const unreadCount = Math.max(
    notificationsQuery.data?.unread ?? 0,
    liveUnread,
  )

  return (
    <div className="relative flex h-full flex-col gap-2 overflow-hidden p-2 pb-[calc(72px+env(safe-area-inset-bottom))] text-slate-200 md:gap-3 md:p-3 md:pb-3">
      {/* Full-page ambient backdrop */}
      <div className="pointer-events-none fixed inset-0 -z-10 bg-[radial-gradient(ellipse_at_top,rgba(30,58,138,0.28),transparent_55%),radial-gradient(ellipse_at_bottom_right,rgba(8,145,178,0.14),transparent_50%)]" />

      <TopBar
        onlineCount={demo ? devices.filter((d) => d.online).length : mergedOnlineCount}
        totalCount={demo ? devices.length : mergedTotalCount}
        sseStatus={sseStatus}
        publicIp={demo ? undefined : publicIp}
        publicIpSince={demo ? undefined : publicIpSince}
        publicIpFlash={publicIpFlash}
        degraded={demo ? false : degraded}
        scan={demo ? undefined : scan}
        scanRunning={scan?.running ?? false}
        scanPhase={scan?.phase}
        scanBusy={scanBusy}
        tailscale={demo ? undefined : systemQuery.data?.tailscale}
        tailscaleCap={demo ? undefined : capabilities?.tailscale}
        security={demo ? undefined : systemQuery.data?.security}
        onLogout={onLogout}
        onRefreshScan={() => void handleRefreshScan()}
        actions={
          <>
            <button
              type="button"
              onClick={onLogout}
              data-testid="auth-logout"
              title="登出"
              className="flex h-9 items-center gap-1 rounded-xl border border-white/10 bg-white/[0.04] px-2.5 text-[11.5px] text-slate-300 transition-colors hover:border-rose-300/40 hover:text-rose-200"
            >
              登出
            </button>
            <NotificationBell
              liveUnread={liveUnread > 0 ? liveUnread : null}
              liveItems={liveNotifications}
            />
          </>
        }
      />

      {!demo && <DegradedBanner capabilities={capabilities} degraded={degraded} />}

      <div className="flex min-h-0 flex-1 gap-2 md:gap-3">
        <Sidebar
          active={view}
          onChange={setView}
          deviceCount={demo ? devices.length : mergedTotalCount}
          unread={unreadCount}
          scan={demo ? undefined : scan}
          degraded={demo ? false : degraded}
          publicIp={demo ? undefined : publicIp}
          tailscale={demo ? undefined : systemQuery.data?.tailscale}
        />

        <main className="relative min-h-0 min-w-0 flex-1">
          {/* Topology stays mounted (preserves viewport) but hidden on other tabs */}
          <div className={view === 'topology' ? 'h-full' : 'hidden'}>
            <TopologyView
              devices={devices}
              demo={demo}
              empty={empty}
              loadError={loadError}
              loading={loading}
              layoutMode={layoutMode}
              onLayoutModeChange={setLayoutMode}
              onRename={setRenameTarget}
              onWake={(d) => void handleWake(d)}
              onAddPortMapping={handleAddPortMapping}
              onViewHistory={setHistoryTarget}
              onCopy={(t, l) => void handleCopy(t, l)}
              onSetType={(d, t) => void handleSetType(d, t)}
              onRefreshScan={() => void handleRefreshScan()}
              onExport={(f) => void handleExport(f)}
              scanRunning={scan?.running ?? false}
              scanPhase={scan?.phase}
              pulseKeys={pulseKeys}
              focusRequest={focusRequest}
              onFocusHandled={onFocusHandled}
              tailscale={demo ? undefined : systemQuery.data?.tailscale}
            />
          </div>

          {view === 'devices' && (
            <DeviceListView
              devices={devices}
              demo={demo}
              empty={empty}
              loadError={loadError}
              loading={loading}
              onRename={setRenameTarget}
              onWake={(d) => void handleWake(d)}
              onViewHistory={setHistoryTarget}
              onCopy={(t, l) => void handleCopy(t, l)}
              onSetType={(d, t) => void handleSetType(d, t)}
              onExport={(f) => void handleExport(f)}
              onSsh={(d) => openSsh({ deviceId: d.id, tab: 'terminal' })}
            />
          )}

          {view === 'services' && (
            <ServicesView
              devices={devices}
              demo={demo}
              onSshService={(deviceId, host, port) => openSsh({ deviceId, host, port, tab: 'terminal' })}
            />
          )}

          {/* SshView stays mounted once visited (hidden otherwise) so an open terminal survives switching pages. */}
          {(sshVisited || view === 'ssh') && (
            <div className={view === 'ssh' ? 'h-full' : 'hidden'}>
              <SshView
                devices={devices}
                demo={demo}
                request={sshRequest}
                onRequestHandled={onSshHandled}
                onToast={(message, kind) => toast.push(message, kind ?? 'info')}
              />
            </div>
          )}

          {view === 'health' && <HealthView devices={devices} demo={demo} />}

          {view === 'ipv6' && <Ipv6View />}

          {view === 'security' && <SecurityView />}

          {view === 'webhooks' && <WebhooksView />}

          {view === 'upnp' && (
            <PortMappingsView
              key={prefillKey}
              devices={devices}
              demo={demo}
              prefillDevice={prefillDevice}
              upnpCapability={capabilities?.upnp}
              systemUpnp={systemQuery.data?.upnp}
              interfaceIp={systemQuery.data?.interface?.ip}
              onToast={(m, k) => toast.push(m, k ?? 'info')}
            />
          )}

          {view === 'settings' && (
            <SettingsView
              health={healthQuery.data}
              system={systemQuery.data}
              scan={scan}
              healthError={healthQuery.isError}
              systemError={systemQuery.isError}
              demo={demo}
              onLogout={onLogout}
            />
          )}
        </main>
      </div>

      <RenameDialog
        device={renameTarget}
        saving={renameMutation.isPending}
        liveUpdateFailed={demo}
        onCancel={() => setRenameTarget(null)}
        onSave={(d, patch) => void handleSaveRename(d, patch)}
      />

      <HistoryDrawer device={historyTarget} demo={demo} onClose={() => setHistoryTarget(null)} />

      {/* Connection-lost toast (only once per transition) */}
      <ConnectionLostNotice open={demo} />
    </div>
  )
}

function ConnectionLostNotice({ open }: { open: boolean }) {
  const [dismissed, setDismissed] = useState(false)
  useEffect(() => {
    if (!open) setDismissed(false)
  }, [open])
  return (
    <AnimatePresence>
      {open && !dismissed && (
        <motion.div
          initial={{ opacity: 0, y: 12 }}
          animate={{ opacity: 1, y: 0 }}
          exit={{ opacity: 0, y: 8 }}
          className="fixed bottom-[calc(76px+env(safe-area-inset-bottom))] left-1/2 z-[700] flex w-max max-w-[calc(100vw-1rem)] -translate-x-1/2 items-center gap-2.5 rounded-xl border border-amber-300/35 bg-amber-500/15 px-3 py-2 text-[11.5px] text-amber-100 shadow-[0_16px_40px_-12px_rgba(0,0,0,0.9)] backdrop-blur md:bottom-5 md:gap-3 md:px-4 md:py-2.5 md:text-[12px]"
          role="status"
        >
          <span className="h-1.5 w-1.5 shrink-0 animate-pulse rounded-full bg-amber-300" />
          <span className="min-w-0">无法连接后端服务（/api/*）。当前展示内置演示数据，不反映真实网络状态。</span>
          <button
            type="button"
            onClick={() => setDismissed(true)}
            className="shrink-0 rounded px-1.5 py-0.5 text-amber-200/80 hover:bg-amber-400/20 hover:text-amber-50"
          >
            知道了
          </button>
        </motion.div>
      )}
    </AnimatePresence>
  )
}
