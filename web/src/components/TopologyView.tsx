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
  Pencil,
  Plus,
  Power,
  Radar,
  RefreshCw,
  ScanLine,
  Tag,
} from 'lucide-react'
import type { Device, DeviceType, TailscaleSystemStatus } from '../api/types'
import {
  DEVICE_TYPE_OPTIONS,
  deviceMeta,
  deviceTitle,
  isTailnet,
  scanPhaseLabel,
} from '../lib/deviceMeta'
import {
  layoutDevices,
  LAYOUT_LABELS,
  pickHandles,
  type LayoutMode,
  type TailnetZone,
} from '../lib/layout'
import { ContextMenu, type MenuItem } from './ContextMenu'
import { DeviceNode, type DeviceNodeData } from './DeviceNode'
import { LanternEdge, type LanternEdgeData } from './LanternEdge'
import { TailnetHubNode, TailnetZoneNode, type TailnetHubData } from './TailnetZoneNode'

const nodeTypes: NodeTypes = { device: DeviceNode, tailnetZone: TailnetZoneNode, tailnetHub: TailnetHubNode }
const edgeTypes: EdgeTypes = { lantern: LanternEdge }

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
  /** /api/system tailscale summary (optional; older backends omit it). */
  tailscale?: TailscaleSystemStatus
}

interface ContextState {
  point: { x: number; y: number }
  device: Device | null
}

/** Non-interactive backdrop node: labelled panel around the tailnet nodes. */
type ZoneNodeData = TailnetZone & {
  tailscale?: TailscaleSystemStatus
  dimmed?: boolean
} & Record<string, unknown>
type TopoNode = Node<DeviceNodeData> | Node<ZoneNodeData> | Node<TailnetHubData>

function buildGraph(
  devices: Device[],
  layoutMode: LayoutMode,
  hoveredId: number | null,
  focusedId: number | null,
  pulseKeys: Record<number, number>,
  tailscale: TailscaleSystemStatus | undefined,
): { nodes: TopoNode[]; edges: Edge<LanternEdgeData>[] } {
  const { positions, centres, tailnet } = layoutDevices(devices, layoutMode)
  const gateway = devices.find((d) => d.is_gateway && !isTailnet(d))

  const nodes: TopoNode[] = devices.map((d) => {
    const pos = positions[d.id] ?? { x: 0, y: 0 }
    const tail = isTailnet(d)
    return {
      id: String(d.id),
      type: 'device',
      position: pos,
      data: {
        device: d,
        highlighted: hoveredId === d.id || focusedId === d.id,
        dimmed: hoveredId != null && hoveredId !== d.id && !d.is_gateway && hoveredId !== gateway?.id,
        pulseKey: pulseKeys[d.id] ?? 0,
      },
      // Hovered node is lifted so its floating action bar stays above neighbours.
      // Tailnet cards sit above the zone backdrop; when a tailnet node is hovered
      // the LAN nodes dim so the tailnet group stands out.
      zIndex: hoveredId === d.id ? 30 : tail ? 2 : d.is_gateway ? 10 : 1,
    } as Node<DeviceNodeData>
  })

  // Tailnet zone backdrop (rendered as a non-draggable node at the back).
  if (tailnet) {
    nodes.unshift({
      id: '__tailnet_zone__',
      type: 'tailnetZone',
      position: { x: tailnet.x, y: tailnet.y },
      data: { ...tailnet, tailscale } as ZoneNodeData,
      draggable: false,
      selectable: false,
      focusable: false,
      connectable: false,
      zIndex: 0,
      // Let clicks/drags pass through the backdrop to the pane.
      style: { pointerEvents: 'none' },
    } as Node<ZoneNodeData>)
    nodes.push({
      id: '__tailnet_hub__',
      type: 'tailnetHub',
      position: { x: Math.round(tailnet.hub.x - 84), y: Math.round(tailnet.hub.y - 30) },
      data: {
        tailnet: tailscale?.tailnet || tailscale?.magic_dns_suffix,
        online: tailscale?.online_count ?? tailnet.online,
        count: tailscale?.peer_count ?? tailnet.count,
        selfIp: tailscale?.self_ip,
      },
      draggable: false,
      selectable: false,
      focusable: false,
      connectable: false,
      zIndex: 1,
      style: { pointerEvents: 'none' },
    } as Node<TailnetHubData>)
  }

  const edges: Edge<LanternEdgeData>[] = []
  if (gateway) {
    for (const d of devices) {
      if (d.id === gateway.id) continue
      // Tailnet nodes are not bridged from the router: they join via the
      // tailnet hub (drawn below), reflecting that they're reached over
      // Tailscale rather than the LAN gateway.
      if (isTailnet(d)) continue
      const from = centres[gateway.id]
      const to = centres[d.id]
      if (!from || !to) continue
      const h = pickHandles(from, to)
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
        data: {
          online: d.online,
          highlighted: related,
          dimmed: hoveredId != null && !related,
          label: deviceTitle(d),
        },
      })
    }
  }

  // Dashed, teal links from the tailnet hub to each tailnet node.
  if (tailnet) {
    for (const n of tailnet.nodes) {
      const related = hoveredId === n.id || (hoveredId != null && devices.some((x) => x.id === hoveredId && isTailnet(x)))
      edges.push({
        id: `tailnet-edge-${n.id}`,
        source: '__tailnet_hub__',
        target: String(n.id),
        sourceHandle: 'right',
        targetHandle: 'left-target',
        type: 'lantern',
        selectable: false,
        focusable: false,
        data: {
          online: n.online,
          highlighted: related,
          dimmed: hoveredId != null && !related,
          tone: 'tailnet',
          animated: true,
          label: deviceTitle(devices.find((d) => d.id === n.id) ?? { ip: '' }),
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
  tailscale,
}: TopologyViewProps) {
  const { fitView } = useReactFlow()
  const [hoveredId, setHoveredId] = useState<number | null>(null)
  const [focusedId, setFocusedId] = useState<number | null>(null)
  const [ctx, setCtx] = useState<ContextState | null>(null)
  // Track which device ids the user has dragged, so refits don't undo manual
  // positions on minor data refreshes.
  const draggedIds = useRef<Set<string>>(new Set())

  const { nodes, edges } = useMemo(
    () => buildGraph(devices, layoutMode, hoveredId, focusedId, pulseKeys, tailscale),
    [devices, layoutMode, hoveredId, focusedId, pulseKeys, tailscale],
  )

  // Drop stale focus/hover if a device disappears.
  useEffect(() => {
    if (focusedId != null && !devices.some((d) => d.id === focusedId)) setFocusedId(null)
    if (hoveredId != null && !devices.some((d) => d.id === hoveredId)) setHoveredId(null)
  }, [devices, focusedId, hoveredId])

  // Refit whenever the layout mode or device count changes.
  const deviceCount = devices.length
  const refit = useCallback(() => {
    window.setTimeout(() => void fitView({ padding: 0.16, duration: 450, maxZoom: 1.1 }), 40)
  }, [fitView])

  useEffect(() => {
    draggedIds.current.clear()
    refit()
  }, [layoutMode, deviceCount, refit])

  // Focus a device when requested (notification click / device list jump).
  useEffect(() => {
    if (!focusRequest) return
    const exists = devices.some((d) => d.id === focusRequest.deviceId)
    if (!exists) return
    setFocusedId(focusRequest.deviceId)
    window.setTimeout(() => {
      void fitView({
        nodes: [{ id: String(focusRequest.deviceId) }],
        padding: 0.6,
        duration: 500,
        maxZoom: 1.3,
      })
    }, 60)
  }, [focusRequest, devices, fitView])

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

  const ctxDevice = ctx?.device ? (devices.find((d) => d.id === ctx.device?.id) ?? ctx.device) : null
  const ctxItems = ctxDevice ? deviceMenu(ctxDevice) : paneMenu
  const ctxTitle = ctxDevice ? deviceTitle(ctxDevice) : '画布'

  return (
    <div className="relative h-full w-full">
      {/* Ambient background glows */}
      <div className="pointer-events-none absolute inset-0 overflow-hidden">
        <div className="animate-float-slow absolute -top-32 left-1/4 h-[420px] w-[420px] rounded-full bg-cyan-500/10 blur-[110px]" />
        <div className="absolute top-1/3 -right-24 h-[380px] w-[380px] rounded-full bg-blue-600/10 blur-[120px]" />
        <div className="absolute -bottom-32 left-1/3 h-[360px] w-[360px] rounded-full bg-violet-600/10 blur-[120px]" />
      </div>

      {devices.length > 0 && (
        <ReactFlow
          nodes={nodes}
          edges={edges}
          nodeTypes={nodeTypes}
          edgeTypes={edgeTypes}
          fitView
          fitViewOptions={{ padding: 0.16, maxZoom: 1.1 }}
          minZoom={0.25}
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
            const d = devices.find((x) => x.id === Number(n.id))
            if (d) onRename(d)
          }}
          onNodeDragStart={(_, n) => {
            draggedIds.current.add(n.id)
          }}
          onNodeContextMenu={(e, n) => {
            e.preventDefault()
            const d = devices.find((x) => x.id === Number(n.id))
            if (!d) {
              // Backdrop / hub nodes: behave like the pane menu.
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
              if (n.type === 'tailnetZone' || n.type === 'tailnetHub') return '#0f766e'
              const d = (n.data as DeviceNodeData | undefined)?.device
              if (!d) return '#475569'
              if (!d.online) return '#334155'
              if (isTailnet(d)) return '#2dd4bf'
              return d.is_gateway ? '#67e8f9' : '#60a5fa'
            }}
            nodeStrokeWidth={0}
            nodeBorderRadius={4}
            style={{ width: 168, height: 112 }}
          />
        </ReactFlow>
      )}

      {/* Empty state: backend reachable, no devices discovered yet */}
      {!loading && !demo && (empty || loadError) && (
        <div className="absolute inset-0 z-[2] flex items-center justify-center p-6">
          <div className="glass flex max-w-[440px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
            <div className="relative flex h-14 w-14 items-center justify-center rounded-full border border-cyan-300/30 bg-cyan-400/10 text-cyan-200">
              {scanRunning ? (
                <Radar size={26} className="animate-spin [animation-duration:3s]" />
              ) : (
                <Radar size={26} />
              )}
            </div>
            {loadError ? (
              <>
                <div className="text-[15px] font-semibold text-rose-200">读取设备列表失败</div>
                <div className="text-[12px] leading-relaxed text-slate-400">{loadError}</div>
              </>
            ) : (
              <>
                <div className="text-[15px] font-semibold text-slate-100">
                  {scanRunning ? '正在执行首轮扫描…' : '尚未发现设备'}
                </div>
                <div className="text-[12px] leading-relaxed text-slate-400">
                  {scanRunning
                    ? `当前阶段：${scanPhaseLabel(scanPhase)}。扫描完成后设备会自动出现在这里。`
                    : '后端已连接，但设备表还是空的。可以点击「刷新扫描」重新发现局域网设备；若刚启动，请等待首轮扫描完成。'}
                </div>
              </>
            )}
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

      {/* Demo-mode banner (backend unreachable) */}
      {demo && (
        <div className="absolute top-3 left-1/2 z-10 -translate-x-1/2 rounded-full border border-amber-300/30 bg-amber-500/15 px-3.5 py-1.5 text-[11.5px] text-amber-100 shadow-[0_8px_30px_-10px_rgba(0,0,0,0.8)] backdrop-blur">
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

export function TopologyView(props: TopologyViewProps) {
  return (
    <ReactFlowProvider>
      <TopologyInner {...props} />
    </ReactFlowProvider>
  )
}
