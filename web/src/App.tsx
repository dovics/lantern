import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import type { Device, LanternEvent } from './api/types'
import { exportDevices, refreshScan, updateDevice, wakeOnLan } from './api/client'
import { DeviceListView } from './components/DeviceListView'
import { HistoryDrawer } from './components/HistoryDrawer'
import { NotificationBell } from './components/NotificationBell'
import { PortMappingsView } from './components/PortMappingsView'
import { RenameDialog } from './components/RenameDialog'
import { SettingsView } from './components/SettingsView'
import { Sidebar, type ViewKey } from './components/Sidebar'
import { TopBar } from './components/TopBar'
import { TopologyView } from './components/TopologyView'
import { useToast } from './components/Toast'
import { queryKeys, useDevicesQuery, useHealthQuery, useNotificationsQuery } from './hooks/queries'
import { useLanternEvents, type SseStatus } from './hooks/useLanternEvents'
import type { LayoutMode } from './lib/layout'
import { deviceTitle } from './lib/deviceMeta'

export default function App() {
  const toast = useToast()
  const queryClient = useQueryClient()

  const [view, setView] = useState<ViewKey>('topology')
  const [layoutMode, setLayoutMode] = useState<LayoutMode>('radial')
  const [renameTarget, setRenameTarget] = useState<Device | null>(null)
  const [historyTarget, setHistoryTarget] = useState<Device | null>(null)
  const [prefillDevice, setPrefillDevice] = useState<Device | null>(null)
  const [localPatch, setLocalPatch] = useState<Record<number, { name: string; note: string }>>({})
  const [liveUnread, setLiveUnread] = useState(0)
  const [sseStatus, setSseStatus] = useState<SseStatus>('connecting')

  const devicesQuery = useDevicesQuery()
  const healthQuery = useHealthQuery()
  const notificationsQuery = useNotificationsQuery()

  const rawDevices = devicesQuery.data?.devices ?? []
  const demo = devicesQuery.data?.demo ?? false

  // Apply optimistic local patches (used when the backend is unreachable and
  // the rename only lives in memory).
  const devices = useMemo(
    () =>
      rawDevices.map((d) => {
        const patch = localPatch[d.id]
        return patch ? { ...d, name: patch.name, note: patch.note } : d
      }),
    [rawDevices, localPatch],
  )

  // --- SSE ---
  const onEvent = useCallback(
    (ev: LanternEvent) => {
      if (ev.type === 'notification') {
        const payload = ev.payload as { title?: string; body?: string; read_all?: number; read_id?: number } | undefined
        if (payload?.read_all !== undefined || payload?.read_id !== undefined) return
        if (payload?.title) {
          toast.push(payload.body ? `${payload.title}：${payload.body}` : payload.title, 'info')
          setLiveUnread((n) => n + 1)
        }
      }
      if (ev.type === 'device') {
        const payload = ev.payload as { id?: number; reason?: string; device?: Device } | undefined
        if (payload?.device && typeof payload.device.id === 'number' && payload.device.mac) {
          const d = payload.device
          if (payload.reason === 'online' || payload.reason === 'offline') {
            toast.push(`设备${payload.reason === 'online' ? '上线' : '离线'}：${deviceTitle(d)}`, 'info')
          } else {
            toast.push(`设备状态更新：${deviceTitle(d)}`, 'success')
          }
        }
      }
    },
    [toast],
  )

  useLanternEvents({ onEvent, onStatus: setSseStatus })

  // Clear SSE-bumped unread count once the notification query refetches.
  useEffect(() => {
    setLiveUnread(0)
  }, [notificationsQuery.dataUpdatedAt])

  // --- actions ---
  const renameMutation = useMutation({
    mutationFn: ({ id, name, note }: { id: number; name: string; note: string }) =>
      updateDevice(id, { name, note }),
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
      try {
        const res = await wakeOnLan(device.id)
        if (res.ok) {
          toast.push(`已发送 Wake-on-LAN 到 ${device.mac}`, 'success')
          void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
        } else {
          toast.push(`Wake-on-LAN 失败：${res.error ?? '未知错误'}`, 'warn')
        }
      } catch (err) {
        const detail = err instanceof Error ? err.message : '未知错误'
        toast.push(`Wake-on-LAN 失败：${deviceTitle(device)}（${detail}）`, 'warn')
      }
    },
    [queryClient, toast],
  )

  // Quick WOL action from the node hover button.
  useEffect(() => {
    const onWolEvent = (e: Event) => {
      const d = (e as CustomEvent<Device>).detail
      if (d) void handleWake(d)
    }
    window.addEventListener('lantern:wol', onWolEvent)
    return () => window.removeEventListener('lantern:wol', onWolEvent)
  }, [handleWake])

  const handleAddPortMapping = useCallback(
    (device: Device) => {
      setPrefillDevice(device)
      setView('upnp')
    },
    [],
  )

  // Leaving the UPnP tab clears the one-shot prefill so the form starts fresh
  // next time.
  useEffect(() => {
    if (view !== 'upnp' && prefillDevice) setPrefillDevice(null)
  }, [view, prefillDevice])

  const handleRefreshScan = useCallback(async () => {
    const res = await refreshScan()
    toast.push(res.message, 'info')
    void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
  }, [queryClient, toast])

  const handleExport = useCallback(async () => {
    await exportDevices(devices)
    toast.push(`已导出 ${devices.length} 台设备为 JSON`, 'success')
  }, [devices, toast])

  const handleSaveRename = useCallback(
    async (device: Device, name: string, note: string) => {
      // Optimistically patch local state so the change is always visible.
      setLocalPatch((prev) => ({ ...prev, [device.id]: { name, note } }))
      try {
        await renameMutation.mutateAsync({ id: device.id, name, note })
        setRenameTarget(null)
        toast.push(`已更新 ${name || device.hostname || device.ip}`, 'success')
      } catch {
        setRenameTarget(null)
        toast.push('后端不可达：修改仅保存在当前页面（演示模式）', 'warn')
      }
    },
    [renameMutation, toast],
  )

  const onlineCount = devices.filter((d) => d.online).length
  const prefillKey = prefillDevice?.id ?? 'none'

  // If the device list stops being demo data, clear optimistic patches.
  const prevDemo = useRef(demo)
  useEffect(() => {
    if (prevDemo.current !== demo) {
      prevDemo.current = demo
      setLocalPatch({})
    }
  }, [demo])

  return (
    <div className="relative flex h-full flex-col gap-3 overflow-hidden p-3 text-slate-200">
      {/* Full-page ambient backdrop */}
      <div className="pointer-events-none fixed inset-0 -z-10 bg-[radial-gradient(ellipse_at_top,rgba(30,58,138,0.28),transparent_55%),radial-gradient(ellipse_at_bottom_right,rgba(8,145,178,0.14),transparent_50%)]" />

      <TopBar
        onlineCount={onlineCount}
        totalCount={devices.length}
        sseStatus={sseStatus}
        actions={<NotificationBell liveUnread={liveUnread > 0 ? liveUnread : null} />}
      />

      <div className="flex min-h-0 flex-1 gap-3">
        <Sidebar active={view} onChange={setView} deviceCount={devices.length} unread={0} />

        <main className="relative min-w-0 flex-1">
          {/* Topology stays mounted (preserves viewport) but hidden on other tabs */}
          <div className={view === 'topology' ? 'h-full' : 'hidden'}>
            <TopologyView
              devices={devices}
              demo={demo}
              layoutMode={layoutMode}
              onLayoutModeChange={setLayoutMode}
              onRename={setRenameTarget}
              onWake={(d) => void handleWake(d)}
              onAddPortMapping={handleAddPortMapping}
              onViewHistory={setHistoryTarget}
              onCopy={(t, l) => void handleCopy(t, l)}
              onRefreshScan={() => void handleRefreshScan()}
              onExport={() => void handleExport()}
            />
          </div>

          {view === 'devices' && (
            <DeviceListView
              devices={devices}
              demo={demo}
              onRename={setRenameTarget}
              onWake={(d) => void handleWake(d)}
              onViewHistory={setHistoryTarget}
              onCopy={(t, l) => void handleCopy(t, l)}
              onSelect={(d) => setHistoryTarget(d)}
            />
          )}

          {view === 'upnp' && (
            <PortMappingsView
              key={prefillKey}
              devices={devices}
              demo={demo}
              prefillDevice={prefillDevice}
              onToast={(m, k) => toast.push(m, k ?? 'info')}
            />
          )}

          {view === 'settings' && (
            <SettingsView health={healthQuery.data} healthError={healthQuery.isError} demo={demo} />
          )}
        </main>
      </div>

      <RenameDialog
        device={renameTarget}
        saving={renameMutation.isPending}
        liveUpdateFailed={demo}
        onCancel={() => setRenameTarget(null)}
        onSave={(d, name, note) => void handleSaveRename(d, name, note)}
      />

      <HistoryDrawer device={historyTarget} onClose={() => setHistoryTarget(null)} />
    </div>
  )
}
