import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Background,
  BackgroundVariant,
  Controls,
  MiniMap,
  ReactFlow,
  ReactFlowProvider,
  useReactFlow,
  type Edge,
  type Node,
  type NodeTypes,
  type EdgeTypes,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import {
  Copy,
  Download,
  FileJson,
  FileSpreadsheet,
  History,
  LayoutGrid,
  Network,
  Pencil,
  Plus,
  Power,
  Radar,
  RefreshCw,
  ScanLine,
  Tag,
  Waypoints,
} from 'lucide-react'
import type { Device, DeviceType, TailscaleSystemStatus } from '../api/types'
import {
  DEVICE_TYPE_OPTIONS,
  deviceMeta,
  deviceTitle,
  isTailnet,
  scanPhaseLabel,
  TAILNET_COLOR,
} from '../lib/deviceMeta'
import {
  layoutDevices,
  layoutTailnetDevices,
  LAYOUT_LABELS,
  NODE_H,
  NODE_W,
  TAILNET_DEVICE_H,
  pickHandles,
  pickRouteHandles,
  radialCurve,
  TAILNET_HUB_H,
  TAILNET_HUB_W,
  type LayoutMode,
} from '../lib/layout'
import { ContextMenu, type MenuItem } from './ContextMenu'
import { DeviceNode, type DeviceNodeData } from './DeviceNode'
import { LanternEdge, type LanternEdgeData } from './LanternEdge'
import { TailnetHubNode, type TailnetHubData } from './TailnetHubNode'

const nodeTypes: NodeTypes = { device: DeviceNode, tailnetHub: TailnetHubNode }
const edgeTypes: EdgeTypes = { lantern: LanternEdge }

export type TopologyTab = 'lan' | 'tailnet'

const TAB_STORAGE_KEY = 'lantern:topology-tab'

function readStoredTab(): TopologyTab {
  try {
    const v = window.localStorage.getItem(TAB_STORAGE_KEY)
    return v === 'tailnet' ? 'tailnet' : 'lan'
  } catch {
    return 'lan'
  }
}

export interface TopologyActions {
  onRename: (device: Device) => void
  onWake: (device: Device) => void
  onAddPortMapping: (device: Device) => void
  onViewHistory: (device: Device) => void
  onCopy: (text: string, label: string) => void
  onSetType: (device: Device, type: DeviceType) => void
  onRefreshScan: () => void
  onExport: (format: 'csv' | 'json') => void
}

interface TopologyViewProps extends TopologyActions {
  devices: Device[]
  /** true only when devices are built-in demo data (backend unreachable). */
  demo: boolean
  /** true when the backend responded but has no devices yet. */
  empty: boolean
  /** non-null when the devices request failed (non-demo error) */
  loadError?: string | null
  /** true while the first devices query is loading. */
  loading: boolean
  layoutMode: LayoutMode
  onLayoutModeChange: (mode: LayoutMode) => void
  scanRunning: boolean
  scanPhase?: string
  /** device id -> counter bumped on every SSE update for pulse animation */
  pulseKeys: Record<number, number>
  /** request to focus/select a device (e.g. from a notification click) */
  focusRequest?: { deviceId: number; key: number } | null
  /** called once a focus request key has been consumed (or abandoned) */
  onFocusHandled?: (key: number) => void
  /** /api/system tailscale summary (optional; older backends omit it). */
  tailscale?: TailscaleSystemStatus
}

interface ContextState {
  point: { x: number; y: number }
  device: Device | null
}

type TopoNode = Node<DeviceNodeData> | Node<TailnetHubData>

function buildGraph(
  network: TopologyTab,
  devices: Device[],
  layoutMode: LayoutMode,
  hoveredId: number | null,
  focusedId: number | null,
  pulseKeys: Record<number, number>,
  tailscale: TailscaleSystemStatus | undefined,
): { nodes: TopoNode[]; edges: Edge<LanternEdgeData>[] } {
  const nodes: TopoNode[] = []
  const edges: Edge<LanternEdgeData>[] = []

  if (network === 'tailnet') {
    if (devices.length === 0) return { nodes, edges }
    const { positions, centres, hub, routes } = layoutTailnetDevices(devices, layoutMode)
    const allRelated = hoveredId != null

    nodes.push({
      id: '__tailnet_hub__',
      type: 'tailnetHub',
      position: { x: Math.round(hub.x - TAILNET_HUB_W / 2), y: Math.round(hub.y - TAILNET_HUB_H / 2) },
      data: {
        tailnet: tailscale?.tailnet || tailscale?.magic_dns_suffix,
        selfIp: tailscale?.self_ip,
        selfHostname: tailscale?.self_hostname,
        online: tailscale?.online_count ?? devices.filter((d) => d.online).length,
        count: tailscale?.peer_count ?? devices.length,
        available: true,
        lastSyncAt: tailscale?.last_sync_at,
      },
      draggable: false,
      selectable: false,
      focusable: false,
      connectable: false,
      zIndex: 2,
      style: { pointerEvents: 'none' },
    } as Node<TailnetHubData>)

    const tailnetHovered = hoveredId != null && devices.some((d) => d.id === hoveredId)
    for (const d of devices) {
      const pos = positions[d.id] ?? { x: 0, y: 0 }
      nodes.push({
        id: String(d.id),
        type: 'device',
        position: pos,
        data: {
          device: d,
          highlighted: hoveredId === d.id || focusedId === d.id,
          dimmed: hoveredId != null && hoveredId !== d.id,
          pulseKey: pulseKeys[d.id] ?? 0,
        },
        zIndex: hoveredId === d.id ? 30 : 1,
      } as Node<DeviceNodeData>)

      const to = centres[d.id]
      if (!to) continue
      const route = routes?.[d.id]
      const h =
        route && route.length >= 2
          ? pickRouteHandles(route)
          : pickHandles(hub, to, { w: TAILNET_HUB_W, h: TAILNET_HUB_H }, { w: NODE_W, h: NODE_H })
      if (!h) continue
      const others = devices
        .filter((o) => o.id !== d.id)
        .map((o) => centres[o.id])
        .filter((p): p is { x: number; y: number } => Boolean(p))
      const curve = route
        ? undefined
        : radialCurve(hub, to, {
            fromSize: { w: TAILNET_HUB_W, h: TAILNET_HUB_H },
            toSize: { w: NODE_W, h: TAILNET_DEVICE_H },
            otherSize: { w: NODE_W, h: TAILNET_DEVICE_H },
            others,
          })
      const related = hoveredId === d.id
      edges.push({
        id: `tailnet-edge-${d.id}`,
        source: '__tailnet_hub__',
        target: String(d.id),
        sourceHandle: h.sourceHandle,
        targetHandle: h.targetHandle,
        type: 'lantern',
        selectable: false,
        focusable: false,
        zIndex: 0,
        data: {
          online: d.online,
          highlighted: related,
          dimmed: allRelated && tailnetHovered && !related,
          tone: 'tailnet',
          animated: true,
          label: deviceTitle(d),
          ...(route ? { route } : {}),
          ...(curve ? { curve } : {}),
        },
      })
    }
    return { nodes, edges }
  }

  // --- LAN topology ---
  const { positions, centres, routes } = layoutDevices(devices, layoutMode)
  const gateway = devices.find((d) => d.is_gateway)

  for (const d of devices) {
    const pos = positions[d.id] ?? { x: 0, y: 0 }
    nodes.push({
      id: String(d.id),
      type: 'device',
      position: pos,
      data: {
        device: d,
        highlighted: hoveredId === d.id || focusedId === d.id,
        dimmed: hoveredId != null && hoveredId !== d.id && !d.is_gateway && hoveredId !== gateway?.id,
        pulseKey: pulseKeys[d.id] ?? 0,
      },
      zIndex: hoveredId === d.id ? 30 : d.is_gateway ? 10 : 1,
    } as Node<DeviceNodeData>)
  }

  if (gateway) {
    for (const d of devices) {
      if (d.id === gateway.id) continue
      const from = centres[gateway.id]
      const to = centres[d.id]
      if (!from || !to) continue
      const route = routes?.[d.id]
      const h = route && route.length >= 2 ? pickRouteHandles(route) : pickHandles(from, to)
      if (!h) continue
      const others = devices
        .filter((o) => o.id !== d.id && o.id !== gateway.id)
        .map((o) => centres[o.id])
        .filter((p): p is { x: number; y: number } => Boolean(p))
      const curve = route
        ? undefined
        : radialCurve(from, to, {
            fromSize: { w: NODE_W, h: NODE_H },
            toSize: { w: NODE_W, h: NODE_H },
            otherSize: { w: NODE_W, h: NODE_H },
            others,
          })
      const related = hoveredId === gateway.id || hoveredId === d.id
      edges.push({
        id: `edge-${gateway.id}-${d.id}`,
        source: String(gateway.id),
        target: String(d.id),
        sourceHandle: h.sourceHandle,
        targetHandle: h.targetHandle,
        type: 'lantern',
        selectable: false,
        focusable: false,
        zIndex: 0,
        data: {
          online: d.online,
          highlighted: related,
          dimmed: hoveredId != null && !related,
          label: deviceTitle(d),
          ...(route ? { route } : {}),
          ...(curve ? { curve } : {}),
        },
      })
    }
  }

  return { nodes, edges }
}

function TopologyInner({
  devices,
  demo,
  empty,
  loadError,
  loading,
  layoutMode,
  onLayoutModeChange,
  onRename,
  onWake,
  onAddPortMapping,
  onViewHistory,
  onCopy,
  onSetType,
  onRefreshScan,
  onExport,
  scanRunning,
  scanPhase,
  pulseKeys,
  focusRequest,
  onFocusHandled,
  tailscale,
}: TopologyViewProps) {
  const { fitView } = useReactFlow()
  const [network, setNetwork] = useState<TopologyTab>(readStoredTab)
  const [hoveredId, setHoveredId] = useState<number | null>(null)
  const [focusedId, setFocusedId] = useState<number | null>(null)
  const [ctx, setCtx] = useState<ContextState | null>(null)
  // Track which device ids the user has dragged, so refits don't undo manual
  // positions on minor data refreshes.
  const draggedIds = useRef<Set<string>>(new Set())

  const lanDevices = useMemo(() => devices.filter((d) => !isTailnet(d)), [devices])
  const tailnetDevices = useMemo(() => devices.filter((d) => isTailnet(d)), [devices])
  const tabDevices = network === 'tailnet' ? tailnetDevices : lanDevices
  const lanOnline = useMemo(() => lanDevices.filter((d) => d.online).length, [lanDevices])
  const tailnetOnline = useMemo(() => tailnetDevices.filter((d) => d.online).length, [tailnetDevices])
  const tailnetAvailable = tailscale ? tailscale.available !== false : undefined
  const tailnetReason = tailscale?.reason || tailscale?.error

  const switchTab = useCallback((next: TopologyTab) => {
    setNetwork((prev) => {
      if (prev === next) return prev
      return next
    })
  }, [])

  const { nodes, edges } = useMemo(
    () => buildGraph(network, tabDevices, layoutMode, hoveredId, focusedId, pulseKeys, tailscale),
    [network, tabDevices, layoutMode, hoveredId, focusedId, pulseKeys, tailscale],
  )

  // Drop stale focus/hover if a device disappears or the tab changes.
  useEffect(() => {
    if (focusedId != null && !tabDevices.some((d) => d.id === focusedId)) setFocusedId(null)
    if (hoveredId != null && !tabDevices.some((d) => d.id === hoveredId)) setHoveredId(null)
  }, [tabDevices, focusedId, hoveredId])

  // Reset transient state and persist the selected tab.
  useEffect(() => {
    setHoveredId(null)
    setFocusedId(null)
    setCtx(null)
    try {
      window.localStorage.setItem(TAB_STORAGE_KEY, network)
    } catch {
      /* storage unavailable */
    }
  }, [network])

  // Refit whenever the tab, layout mode or active device count changes.
  const deviceCount = tabDevices.length
  // Large topologies get a tighter fit margin so cards stay as readable as
  // possible at the minimum zoom level.
  const fitPadding = deviceCount >= 15 ? 0.05 : 0.16
  const refit = useCallback(() => {
    window.setTimeout(() => void fitView({ padding: fitPadding, duration: 450, maxZoom: 1.1 }), 40)
  }, [fitView, fitPadding])

  useEffect(() => {
    draggedIds.current.clear()
    refit()
  }, [network, layoutMode, deviceCount, refit])

  // Focus a device when requested (notification click / device list jump);
  // jump to the tab that owns it if needed. A request is one-shot: when the
  // target tab is settled we focus once, then tell the parent to clear it.
  const handledFocusKey = useRef<number | null>(null)
  useEffect(() => {
    if (!focusRequest || handledFocusKey.current === focusRequest.key) return
    const target = devices.find((d) => d.id === focusRequest.deviceId)
    if (!target) return
    const want: TopologyTab = isTailnet(target) ? 'tailnet' : 'lan'
    if (want !== network) {
      // Wait for the tab to render before measuring/fitting nodes.
      switchTab(want)
      return
    }
    handledFocusKey.current = focusRequest.key
    setFocusedId(target.id)
    onFocusHandled?.(focusRequest.key)
    window.setTimeout(() => {
      void fitView({
        nodes: [{ id: String(target.id) }],
        padding: 0.6,
        duration: 500,
        maxZoom: 1.3,
      })
    }, 60)
  }, [focusRequest, devices, network, switchTab, fitView, onFocusHandled])

  const closeCtx = useCallback(() => setCtx(null), [])

  const deviceMenu = useCallback(
    (device: Device): MenuItem[] => {
      const typeChildren: MenuItem[] = DEVICE_TYPE_OPTIONS.map((t) => ({
        id: `type-${t}`,
        label: deviceMeta(t).label,
        icon: Tag,
        hint: device.type === t ? (device.type_source === 'manual' ? '已手动指定' : '当前') : undefined,
        onSelect: () => onSetType(device, t),
      }))
      return [
        {
          id: 'rename',
          label: '重命名 / 备注',
          icon: Pencil,
          onSelect: () => onRename(device),
        },
        {
          id: 'type',
          label: `设备类型：${deviceMeta(device.type).label}`,
          icon: Tag,
          children: typeChildren,
        },
        {
          id: 'wol',
          label: isTailnet(device) ? 'Wake-on-LAN（仅支持局域网设备）' : 'Wake-on-LAN',
          icon: Power,
          disabled: isTailnet(device),
          onSelect: () => onWake(device),
        },
        {
          id: 'upnp',
          label: isTailnet(device) ? '添加 UPnP 端口映射（Tailscale 节点不支持）' : '添加 UPnP 端口映射',
          icon: Plus,
          separatorBefore: true,
          disabled: isTailnet(device),
          onSelect: () => onAddPortMapping(device),
        },
        {
          id: 'history',
          label: '查看在线历史',
          icon: History,
          onSelect: () => onViewHistory(device),
        },
        {
          id: 'copy-ip',
          label: `复制 IP${device.ip ? `（${device.ip}）` : ''}`,
          icon: Copy,
          separatorBefore: true,
          disabled: !device.ip,
          onSelect: () => onCopy(device.ip, 'IP'),
        },
        {
          id: 'copy-mac',
          label: device.mac ? `复制 MAC（${device.mac}）` : '复制 MAC（Tailscale 节点无 MAC）',
          icon: Copy,
          disabled: !device.mac,
          onSelect: () => onCopy(device.mac, 'MAC'),
        },
      ]
    },
    [onRename, onWake, onAddPortMapping, onViewHistory, onCopy, onSetType],
  )

  const paneMenu = useMemo<MenuItem[]>(
    () => [
      {
        id: 'refresh',
        label: scanRunning ? '刷新扫描（进行中…）' : '刷新扫描',
        icon: RefreshCw,
        hint: scanRunning ? scanPhaseLabel(scanPhase) : undefined,
        onSelect: onRefreshScan,
      },
      {
        id: 'export',
        label: '导出设备清单',
        icon: Download,
        separatorBefore: true,
        children: [
          { id: 'export-csv', label: '导出 CSV', icon: FileSpreadsheet, onSelect: () => onExport('csv') },
          { id: 'export-json', label: '导出 JSON', icon: FileJson, onSelect: () => onExport('json') },
        ],
      },
      {
        id: 'layout-radial',
        label: LAYOUT_LABELS.radial,
        icon: LayoutGrid,
        separatorBefore: true,
        hint: layoutMode === 'radial' ? '当前' : undefined,
        onSelect: () => onLayoutModeChange('radial'),
      },
      {
        id: 'layout-ring',
        label: LAYOUT_LABELS.ring,
        icon: ScanLine,
        hint: layoutMode === 'ring' ? '当前' : undefined,
        onSelect: () => onLayoutModeChange('ring'),
      },
      {
        id: 'layout-grid',
        label: LAYOUT_LABELS.grid,
        icon: LayoutGrid,
        hint: layoutMode === 'grid' ? '当前' : undefined,
        onSelect: () => onLayoutModeChange('grid'),
      },
    ],
    [layoutMode, onLayoutModeChange, onExport, onRefreshScan, scanRunning, scanPhase],
  )

  const ctxDevice = ctx?.device ? (tabDevices.find((d) => d.id === ctx.device?.id) ?? ctx.device) : null
  const ctxItems = ctxDevice ? deviceMenu(ctxDevice) : paneMenu
  const ctxTitle = ctxDevice ? deviceTitle(ctxDevice) : network === 'tailnet' ? 'Tailscale 画布' : '局域网画布'

  const isTailnetTab = network === 'tailnet'
  const showGraph = tabDevices.length > 0
  const showLoadError = !loading && !demo && Boolean(loadError)
  const showLanEmpty = !loading && !demo && !loadError && !isTailnetTab && lanDevices.length === 0
  const showTailnetEmpty = !loading && !demo && !loadError && isTailnetTab && tailnetDevices.length === 0
  const showInitialEmpty = !loading && !demo && !loadError && empty && !isTailnetTab

  return (
    <div className="relative h-full w-full" data-topology-tab={network}>
      {/* Ambient background glows */}
      <div className="pointer-events-none absolute inset-0 overflow-hidden">
        <div className="animate-float-slow absolute -top-32 left-1/4 h-[420px] w-[420px] rounded-full bg-cyan-500/10 blur-[110px]" />
        <div className="absolute top-1/3 -right-24 h-[380px] w-[380px] rounded-full bg-blue-600/10 blur-[120px]" />
        <div className="absolute -bottom-32 left-1/3 h-[360px] w-[360px] rounded-full bg-violet-600/10 blur-[120px]" />
      </div>

      {/* Network tabs (dark glass segmented control) */}
      <div className="absolute top-3 left-1/2 z-10 -translate-x-1/2">
        <div
          role="tablist"
          aria-label="拓扑网络切换"
          className="glass-strong flex items-center gap-1 rounded-full p-1 shadow-[0_12px_40px_-16px_rgba(0,0,0,0.9)]"
          data-testid="topology-tabs"
        >
          <TabButton
            active={!isTailnetTab}
            onClick={() => switchTab('lan')}
            icon={<Network size={13} />}
            label="局域网拓扑"
            badge={`LAN ${lanDevices.length}`}
            hint={lanOnline < lanDevices.length ? `${lanOnline} 在线` : undefined}
            tone="lan"
            testId="topology-tab-lan"
          />
          <TabButton
            active={isTailnetTab}
            onClick={() => switchTab('tailnet')}
            icon={<Waypoints size={13} />}
            label="Tailscale 拓扑"
            badge={`Tailscale ${tailnetDevices.length}${tailnetDevices.length > 0 ? ` · ${tailnetOnline} 在线` : ''}`}
            hint={tailnetAvailable === false ? '不可用' : undefined}
            tone="tailnet"
            testId="topology-tab-tailnet"
          />
        </div>
      </div>

      {showGraph && (
        <ReactFlow
          key={network}
          nodes={nodes}
          edges={edges}
          nodeTypes={nodeTypes}
          edgeTypes={edgeTypes}
          fitView
          fitViewOptions={{ padding: fitPadding, maxZoom: 1.1 }}
          minZoom={0.2}
          maxZoom={1.8}
          nodesConnectable={false}
          edgesFocusable={false}
          elementsSelectable
          proOptions={{ hideAttribution: true }}
          defaultEdgeOptions={{ type: 'lantern' }}
          onNodeMouseEnter={(_, n) => {
            const id = Number(n.id)
            if (Number.isFinite(id) && n.type === 'device') setHoveredId(id)
          }}
          onNodeMouseLeave={() => setHoveredId(null)}
          onNodeClick={(_, n) => {
            const id = Number(n.id)
            if (!Number.isFinite(id) || n.type !== 'device') return
            setFocusedId((prev) => (prev === id ? null : id))
          }}
          onNodeDoubleClick={(_, n) => {
            const d = tabDevices.find((x) => x.id === Number(n.id))
            if (d) onRename(d)
          }}
          onNodeDragStart={(_, n) => {
            draggedIds.current.add(n.id)
          }}
          onNodeContextMenu={(e, n) => {
            e.preventDefault()
            const d = tabDevices.find((x) => x.id === Number(n.id))
            if (!d) {
              // Hub node: behave like the pane menu.
              setCtx({ point: { x: e.clientX, y: e.clientY }, device: null })
              return
            }
            setFocusedId(d.id)
            setCtx({ point: { x: e.clientX, y: e.clientY }, device: d })
          }}
          onPaneContextMenu={(e) => {
            e.preventDefault()
            setCtx({ point: { x: e.clientX, y: e.clientY }, device: null })
          }}
          onPaneClick={() => {
            setFocusedId(null)
            closeCtx()
          }}
          onEdgeMouseEnter={(_, edge) => {
            const src = Number(edge.source)
            setHoveredId(Number.isFinite(src) ? src : null)
          }}
          onEdgeClick={() => {}}
          onEdgeMouseLeave={() => setHoveredId(null)}
          className="relative z-[1]"
        >
          <Background variant={BackgroundVariant.Dots} gap={26} size={1.2} color="rgb(148 163 184 / 0.22)" />
          <Controls showInteractive={false} position="bottom-right" />
          <MiniMap
            pannable
            zoomable
            position="bottom-left"
            maskColor="rgb(5 8 16 / 0.72)"
            nodeColor={(n) => {
              if (n.type === 'tailnetHub') return TAILNET_COLOR
              const d = (n.data as DeviceNodeData | undefined)?.device
              if (!d) return '#475569'
              if (!d.online) return '#334155'
              if (isTailnet(d)) return TAILNET_COLOR
              return d.is_gateway ? '#67e8f9' : '#60a5fa'
            }}
            nodeStrokeWidth={0}
            nodeBorderRadius={4}
            style={{ width: 168, height: 112 }}
          />
        </ReactFlow>
      )}

      {/* Load error state */}
      {showLoadError && (
        <div className="absolute inset-0 z-[2] flex items-center justify-center p-6">
          <div className="glass flex max-w-[440px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
            <div className="flex h-14 w-14 items-center justify-center rounded-full border border-rose-300/30 bg-rose-400/10 text-rose-200">
              <Radar size={26} />
            </div>
            <div className="text-[15px] font-semibold text-rose-200">读取设备列表失败</div>
            <div className="text-[12px] leading-relaxed text-slate-400">{loadError}</div>
            <button
              type="button"
              onClick={onRefreshScan}
              disabled={scanRunning}
              className="mt-1 flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <RefreshCw size={14} className={scanRunning ? 'animate-spin' : ''} />
              刷新扫描
            </button>
          </div>
        </div>
      )}

      {/* Initial empty / LAN empty state */}
      {(showInitialEmpty || showLanEmpty) && (
        <div className="absolute inset-0 z-[2] flex items-center justify-center p-6">
          <div className="glass flex max-w-[440px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
            <div className="relative flex h-14 w-14 items-center justify-center rounded-full border border-cyan-300/30 bg-cyan-400/10 text-cyan-200">
              {scanRunning ? (
                <Radar size={26} className="animate-spin [animation-duration:3s]" />
              ) : (
                <Radar size={26} />
              )}
            </div>
            <div className="text-[15px] font-semibold text-slate-100">
              {scanRunning ? '正在执行首轮扫描…' : showLanEmpty && !showInitialEmpty ? '尚未发现局域网设备' : '尚未发现设备'}
            </div>
            <div className="text-[12px] leading-relaxed text-slate-400">
              {scanRunning
                ? `当前阶段：${scanPhaseLabel(scanPhase)}。扫描完成后设备会自动出现在这里。`
                : '后端已连接，但局域网设备表还是空的。可以点击「刷新扫描」重新发现局域网设备；若刚启动，请等待首轮扫描完成。'}
            </div>
            <div className="mt-1 flex items-center gap-2">
              <button
                type="button"
                onClick={onRefreshScan}
                disabled={scanRunning}
                className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-50"
              >
                <RefreshCw size={14} className={scanRunning ? 'animate-spin' : ''} />
                {scanRunning ? '扫描中…' : '刷新扫描'}
              </button>
            </div>
          </div>
        </div>
      )}

      {/* Tailscale tab empty / unavailable state */}
      {showTailnetEmpty && (
        <div className="absolute inset-0 z-[2] flex items-center justify-center p-6">
          <div
            className="glass flex max-w-[460px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center"
            data-testid="tailnet-empty-state"
          >
            <div className="relative flex h-14 w-14 items-center justify-center rounded-full border border-teal-300/30 bg-teal-400/10 text-teal-200">
              <Waypoints size={26} />
            </div>
            {tailnetAvailable === false ? (
              <>
                <div className="text-[15px] font-semibold text-teal-50">Tailscale 暂不可用</div>
                <div className="text-[12px] leading-relaxed text-slate-400">
                  {tailnetReason || '未检测到可用的 Tailscale LocalAPI。'}
                </div>
                <div className="rounded-xl border border-teal-300/15 bg-teal-400/[0.05] px-3.5 py-2 text-[11.5px] leading-relaxed text-teal-100/80">
                  在 x99 上安装并连接 Tailscale（确认 <span className="font-mono text-teal-200/90">/var/run/tailscale/tailscaled.sock</span> 可读）后会自动发现 tailnet 节点；
                  也可用环境变量 <span className="font-mono text-teal-200/90">LANTERN_TAILSCALE=auto</span>（默认）启用。Tailscale 为可选增强，不影响局域网发现。
                </div>
              </>
            ) : (
              <>
                <div className="text-[15px] font-semibold text-teal-50">尚未发现 Tailscale 节点</div>
                <div className="text-[12px] leading-relaxed text-slate-400">
                  当前 tailnet 中还没有可发现的 peer 节点。在 x99 上安装并连接 Tailscale 后会自动发现并显示在这里。
                </div>
                <div className="rounded-xl border border-teal-300/15 bg-teal-400/[0.05] px-3.5 py-2 text-[11.5px] leading-relaxed text-teal-100/80">
                  LANtern 通过本机 tailscaled LocalAPI 只读同步节点（每 60 秒），不会扫描 100.64.0.0/10 网段。
                  {tailscale?.self_ip ? `本机 tailnet IP：${tailscale.self_ip}。` : ''}
                </div>
              </>
            )}
            <button
              type="button"
              onClick={() => switchTab('lan')}
              className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-2 text-[12.5px] text-slate-200 hover:border-cyan-300/35 hover:text-cyan-100"
            >
              <Network size={14} /> 返回局域网拓扑
            </button>
          </div>
        </div>
      )}

      {/* Demo-mode banner (backend unreachable) */}
      {demo && (
        <div className="absolute bottom-3 left-1/2 z-10 -translate-x-1/2 rounded-full border border-amber-300/30 bg-amber-500/15 px-3.5 py-1.5 text-[11.5px] text-amber-100 shadow-[0_8px_30px_-10px_rgba(0,0,0,0.8)] backdrop-blur">
          <span className="mr-1.5 inline-block h-1.5 w-1.5 rounded-full bg-amber-300 align-middle" />
          演示数据 · 无法连接后端（仅展示本地示例，不可操作真实设备）
        </div>
      )}

      {/* Hint */}
      <div className="pointer-events-none absolute right-4 bottom-4 z-10 hidden text-[11px] text-slate-500 md:block">
        右键画布 / 节点打开操作菜单 · 双击节点重命名 · 滚轮缩放
      </div>

      <ContextMenu point={ctx?.point ?? null} items={ctxItems} title={ctxTitle} onClose={closeCtx} />
    </div>
  )
}

function TabButton({
  active,
  onClick,
  icon,
  label,
  badge,
  hint,
  tone,
  testId,
}: {
  active: boolean
  onClick: () => void
  icon: React.ReactNode
  label: string
  badge: string
  hint?: string
  tone: 'lan' | 'tailnet'
  testId: string
}) {
  const activeCls =
    tone === 'tailnet'
      ? 'bg-gradient-to-r from-teal-400/25 to-teal-500/10 text-teal-50 ring-1 ring-teal-300/40'
      : 'bg-gradient-to-r from-cyan-400/22 to-blue-500/10 text-cyan-50 ring-1 ring-cyan-300/40'
  return (
    <button
      type="button"
      role="tab"
      aria-selected={active}
      onClick={onClick}
      data-testid={testId}
      className={[
        'flex items-center gap-1.5 rounded-full px-3 py-1.5 text-[12px] transition-all',
        active ? activeCls : 'text-slate-400 hover:bg-white/[0.06] hover:text-slate-200',
      ].join(' ')}
    >
      <span className={active ? (tone === 'tailnet' ? 'text-teal-300' : 'text-cyan-300') : 'text-slate-500'}>{icon}</span>
      <span className="whitespace-nowrap font-medium">{label}</span>
      <span
        className={[
          'whitespace-nowrap rounded-full px-1.5 py-px font-mono text-[10px]',
          active
            ? tone === 'tailnet'
              ? 'bg-teal-400/20 text-teal-100'
              : 'bg-cyan-400/20 text-cyan-100'
            : 'bg-white/5 text-slate-500',
        ].join(' ')}
      >
        {badge}
      </span>
      {hint && <span className="hidden whitespace-nowrap text-[10px] text-slate-500 lg:inline">{hint}</span>}
    </button>
  )
}

export function TopologyView(props: TopologyViewProps) {
  return (
    <ReactFlowProvider>
      <TopologyInner {...props} />
    </ReactFlowProvider>
  )
}
