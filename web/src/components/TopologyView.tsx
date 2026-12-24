import { useCallback, useEffect, useMemo, useState } from 'react'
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
  History,
  LayoutGrid,
  Pencil,
  Plus,
  Power,
  RefreshCw,
  ScanLine,
} from 'lucide-react'
import type { Device } from '../api/types'
import { deviceTitle } from '../lib/deviceMeta'
import { layoutDevices, LAYOUT_LABELS, pickHandles, type LayoutMode } from '../lib/layout'
import { ContextMenu, type MenuItem } from './ContextMenu'
import { DeviceNode, type DeviceNodeData } from './DeviceNode'
import { LanternEdge, type LanternEdgeData } from './LanternEdge'

const nodeTypes: NodeTypes = { device: DeviceNode }
const edgeTypes: EdgeTypes = { lantern: LanternEdge }

export interface TopologyActions {
  onRename: (device: Device) => void
  onWake: (device: Device) => void
  onAddPortMapping: (device: Device) => void
  onViewHistory: (device: Device) => void
  onCopy: (text: string, label: string) => void
  onRefreshScan: () => void
  onExport: () => void
}

interface TopologyViewProps extends TopologyActions {
  devices: Device[]
  /** Set when devices come from the built-in mock fallback. */
  demo: boolean
  layoutMode: LayoutMode
  onLayoutModeChange: (mode: LayoutMode) => void
}

interface ContextState {
  point: { x: number; y: number }
  device: Device | null
}

function buildGraph(
  devices: Device[],
  layoutMode: LayoutMode,
  hoveredId: number | null,
  focusedId: number | null,
): { nodes: Node<DeviceNodeData>[]; edges: Edge<LanternEdgeData>[] } {
  const { positions, centres } = layoutDevices(devices, layoutMode)
  const gateway = devices.find((d) => d.is_gateway)

  const nodes: Node<DeviceNodeData>[] = devices.map((d) => {
    const pos = positions[d.id] ?? { x: 0, y: 0 }
    return {
      id: String(d.id),
      type: 'device',
      position: pos,
      data: {
        device: d,
        highlighted: hoveredId === d.id || focusedId === d.id,
        dimmed: hoveredId != null && hoveredId !== d.id && !d.is_gateway && hoveredId !== gateway?.id,
      },
      draggable: true,
      selectable: true,
      zIndex: d.is_gateway ? 10 : 1,
    }
  })

  const edges: Edge<LanternEdgeData>[] = []
  if (gateway) {
    for (const d of devices) {
      if (d.id === gateway.id) continue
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
  return { nodes, edges }
}

function TopologyInner({
  devices,
  demo,
  layoutMode,
  onLayoutModeChange,
  onRename,
  onWake,
  onAddPortMapping,
  onViewHistory,
  onCopy,
  onRefreshScan,
  onExport,
}: TopologyViewProps) {
  const { fitView } = useReactFlow()
  const [hoveredId, setHoveredId] = useState<number | null>(null)
  const [focusedId, setFocusedId] = useState<number | null>(null)
  const [ctx, setCtx] = useState<ContextState | null>(null)

  const { nodes, edges } = useMemo(
    () => buildGraph(devices, layoutMode, hoveredId, focusedId),
    [devices, layoutMode, hoveredId, focusedId],
  )

  // Refit whenever the layout mode or device count changes.
  const deviceCount = devices.length
  const refit = useCallback(() => {
    window.setTimeout(() => void fitView({ padding: 0.18, duration: 450 }), 30)
  }, [fitView])

  useEffect(() => {
    // Refit after React Flow applies the new positions.
    refit()
  }, [layoutMode, deviceCount, refit])

  const closeCtx = useCallback(() => setCtx(null), [])

  const deviceMenu = useCallback(
    (device: Device): MenuItem[] => [
      {
        id: 'rename',
        label: '重命名 / 备注',
        icon: Pencil,
        onSelect: () => onRename(device),
      },
      {
        id: 'wol',
        label: 'Wake-on-LAN',
        icon: Power,
        hint: '占位',
        onSelect: () => onWake(device),
      },
      {
        id: 'upnp',
        label: '添加 UPnP 端口映射',
        icon: Plus,
        hint: '占位',
        onSelect: () => onAddPortMapping(device),
      },
      {
        id: 'history',
        label: '查看历史',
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
        label: `复制 MAC（${device.mac}）`,
        icon: Copy,
        disabled: !device.mac,
        onSelect: () => onCopy(device.mac, 'MAC'),
      },
    ],
    [onRename, onWake, onAddPortMapping, onViewHistory, onCopy],
  )

  const paneMenu = useMemo<MenuItem[]>(
    () => [
      {
        id: 'refresh',
        label: '刷新扫描',
        icon: RefreshCw,
        hint: '占位',
        onSelect: onRefreshScan,
      },
      {
        id: 'export',
        label: '导出设备清单（JSON）',
        icon: Download,
        onSelect: onExport,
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
    [layoutMode, onLayoutModeChange, onExport, onRefreshScan],
  )

  const ctxItems = ctx?.device ? deviceMenu(ctx.device) : paneMenu
  const ctxTitle = ctx?.device ? deviceTitle(ctx.device) : '画布'

  return (
    <div className="relative h-full w-full">
      {/* Ambient background glows */}
      <div className="pointer-events-none absolute inset-0 overflow-hidden">
        <div className="animate-float-slow absolute -top-32 left-1/4 h-[420px] w-[420px] rounded-full bg-cyan-500/10 blur-[110px]" />
        <div className="absolute top-1/3 -right-24 h-[380px] w-[380px] rounded-full bg-blue-600/10 blur-[120px]" />
        <div className="absolute -bottom-32 left-1/3 h-[360px] w-[360px] rounded-full bg-violet-600/10 blur-[120px]" />
      </div>

      <ReactFlow
        nodes={nodes}
        edges={edges}
        nodeTypes={nodeTypes}
        edgeTypes={edgeTypes}
        fitView
        fitViewOptions={{ padding: 0.18, maxZoom: 1.15 }}
        minZoom={0.35}
        maxZoom={1.8}
        nodesConnectable={false}
        edgesFocusable={false}
        elementsSelectable
        proOptions={{ hideAttribution: true }}
        defaultEdgeOptions={{ type: 'lantern' }}
        onNodeMouseEnter={(_, n) => setHoveredId(Number(n.id))}
        onNodeMouseLeave={() => setHoveredId(null)}
        onNodeClick={(_, n) => setFocusedId((prev) => (prev === Number(n.id) ? null : Number(n.id)))}
        onNodeDoubleClick={(_, n) => {
          const d = devices.find((x) => x.id === Number(n.id))
          if (d) onRename(d)
        }}
        onNodeContextMenu={(e, n) => {
          e.preventDefault()
          const d = devices.find((x) => x.id === Number(n.id))
          if (!d) return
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
            const d = (n.data as DeviceNodeData | undefined)?.device
            if (!d) return '#475569'
            if (!d.online) return '#334155'
            return d.is_gateway ? '#67e8f9' : '#60a5fa'
          }}
          nodeStrokeWidth={0}
          nodeBorderRadius={4}
          style={{ width: 168, height: 112 }}
        />
      </ReactFlow>

      {/* Demo-mode badge */}
      {demo && (
        <div className="glass absolute top-4 left-1/2 z-10 -translate-x-1/2 rounded-full px-3.5 py-1.5 text-[11.5px] text-amber-200/90">
          <span className="mr-1.5 inline-block h-1.5 w-1.5 rounded-full bg-amber-300 align-middle" />
          内置演示数据 · 后端未返回设备或不可达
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
