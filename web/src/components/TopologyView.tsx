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
  LayoutDashboard,
  LayoutGrid,
  Layers,
  LoaderCircle,
  Network,
  Pencil,
  Plus,
  Power,
  Radar,
  RefreshCw,
  ScanLine,
  Tag,
  Trash2,
  Waypoints,
} from 'lucide-react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import type { Device, DeviceType, TailscaleSystemStatus, TopologyBoard } from '../api/types'
import { createBoard, deleteBoard, updateBoard, ApiError, errorMessage } from '../api/client'
import { queryKeys, useBoardsQuery, useDeviceLinksQuery } from '../hooks/queries'
import { useToast } from './Toast'
import { BoardDialog } from './BoardDialog'
import { isP3NotReady } from '../lib/p3Error'
import {
  DEVICE_TYPE_OPTIONS,
  deviceMeta,
  deviceTitle,
  isTailnet,
  scanPhaseLabel,
  TAILNET_COLOR,
} from '../lib/deviceMeta'
import {
  combinedFocusTarget,
  linksFeatureAvailable,
  mergedTailnetIds,
} from '../lib/deviceLinks'
import { buildLinkMenuItems } from './DeviceLinkMenu'
import { useDeviceLinkActions } from '../hooks/useDeviceLinkActions'
import {
  COMBINED_MERGED_H,
  layoutCombinedDevices,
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
import { BoardCanvas } from './TopologyBoardView'
import { useLongPress } from '../lib/useLongPress'

const nodeTypes: NodeTypes = { device: DeviceNode, tailnetHub: TailnetHubNode }
const edgeTypes: EdgeTypes = { lantern: LanternEdge }

export type TopologyTab = 'lan' | 'tailnet' | 'combined'
/** Active topology view: a built-in network tab or a custom board (`board:<id>`). */
export type TopologySelection = TopologyTab | `board:${number}`

const TAB_STORAGE_KEY = 'lantern:topology-tab'

function readStoredTab(): TopologySelection {
  try {
    const v = window.localStorage.getItem(TAB_STORAGE_KEY)
    if (v === 'tailnet' || v === 'lan' || v === 'combined') return v
    const m = /^board:(\d+)$/.exec(v ?? '')
    if (m) return `board:${Number(m[1])}` as TopologySelection
    // No stored selection (first visit): the combined LAN+Tailscale view is
    // the default page; an explicit older stored value is still respected.
    return 'combined'
  } catch {
    return 'combined'
  }
}

function isBoardSelection(v: TopologySelection): v is `board:${number}` {
  return v.startsWith('board:')
}

function boardIdOf(v: TopologySelection): number | null {
  return isBoardSelection(v) ? Number(v.slice('board:'.length)) : null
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
  /** extra (board-specific) menu items shown for a device node */
  extraItems?: MenuItem[]
}

type TopoNode = Node<DeviceNodeData> | Node<TailnetHubData>

const HUB_NODE_ID = '__tailnet_hub__'
/** Sentinel hoveredId used while the pointer is over the Tailscale hub card. */
const HUB_HOVER_SENTINEL = -999
/** Maps an edge source node id back to the hovered device/sentinel id. */
function edgeHoverId(source: string): number | null {
  if (source === HUB_NODE_ID) return HUB_HOVER_SENTINEL
  const n = Number(source)
  return Number.isFinite(n) ? n : null
}

/**
 * Combined LAN + Tailscale topology graph:
 * - gateway ↔ LAN devices (linked LAN devices become one merged node showing
 *   both networks; the linked tailnet record is NOT rendered separately);
 * - Tailscale hub ↔ tailnet-only devices (unlinked tailnet records);
 * - Tailscale hub ↔ LAN gateway (bridge between the two cores).
 * Hovering/focusing/long-press always uses the real device id: the LAN primary
 * id for a merged node, the tailnet id for a tailnet-only node.
 */
function buildCombinedGraph(
  all: Device[],
  layoutMode: LayoutMode,
  hoveredId: number | null,
  focusedId: number | null,
  pulseKeys: Record<number, number>,
  tailscale: TailscaleSystemStatus | undefined,
): { nodes: TopoNode[]; edges: Edge<LanternEdgeData>[] } {
  const nodes: TopoNode[] = []
  const edges: Edge<LanternEdgeData>[] = []
  const lanDevices = all.filter((d) => !isTailnet(d))
  const tailnetAll = all.filter((d) => isTailnet(d))
  const mergedIds = mergedTailnetIds(all)
  const tailnetAvailable = tailscale ? tailscale.available !== false : true
  // When Tailscale is unavailable the combined view still shows LAN devices
  // (incl. their merged tailnet info from stored links) but hides the hub and
  // the stale tailnet-only peers.
  const tailnetOnly = tailnetAvailable ? tailnetAll.filter((d) => !mergedIds.has(d.id)) : []
  if (lanDevices.length === 0 && tailnetOnly.length === 0 && mergedIds.size === 0) return { nodes, edges }

  const mergedByLan = new Map<number, Device>()
  for (const d of tailnetAll) {
    if (!mergedIds.has(d.id)) continue
    const lanId = d.link?.linked_device_id
    if (lanId != null) mergedByLan.set(lanId, d)
  }
  const includeHub = tailnetAvailable && (tailnetOnly.length > 0 || mergedByLan.size > 0)

  const heights: Record<number, number> = {}
  let maxH = NODE_H
  for (const d of lanDevices) {
    if (mergedByLan.has(d.id)) {
      heights[d.id] = COMBINED_MERGED_H
      maxH = Math.max(maxH, COMBINED_MERGED_H)
    }
  }
  for (const d of tailnetOnly) {
    heights[d.id] = TAILNET_DEVICE_H
    maxH = Math.max(maxH, TAILNET_DEVICE_H)
  }

  const { positions, centres, routes, hub, gatewayCentre } = layoutCombinedDevices(lanDevices, tailnetOnly, layoutMode, {
    includeHub,
    heights,
  })
  const gateway = lanDevices.find((d) => d.is_gateway) ?? null
  const otherSize = { w: NODE_W, h: maxH }
  const allCentres = [...lanDevices, ...tailnetOnly]
    .map((d) => centres[d.id])
    .filter((p): p is { x: number; y: number } => Boolean(p))
  const hoveredLan = hoveredId != null && lanDevices.some((d) => d.id === hoveredId)
  const hoveredTail = hoveredId != null && tailnetOnly.some((d) => d.id === hoveredId)
  const hoveredHub = hoveredId === HUB_HOVER_SENTINEL
  const allRelated = hoveredId != null

  // Tailscale hub card (hidden when Tailscale is unavailable or there is no
  // tailnet relation at all — the combined page then shows LAN devices only).
  if (includeHub) {
    nodes.push({
      id: HUB_NODE_ID,
      type: 'tailnetHub',
      position: { x: Math.round(hub.x - TAILNET_HUB_W / 2), y: Math.round(hub.y - TAILNET_HUB_H / 2) },
      data: {
        tailnet: tailscale?.tailnet || tailscale?.magic_dns_suffix,
        selfIp: tailscale?.self_ip,
        selfHostname: tailscale?.self_hostname,
        online: tailscale?.online_count ?? tailnetAll.filter((d) => d.online).length,
        count: tailscale?.peer_count ?? tailnetAll.length,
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
  }

  // LAN devices (merged ones carry their linked tailnet record in `data`).
  for (const d of lanDevices) {
    const pos = positions[d.id] ?? { x: 0, y: 0 }
    const merged = mergedByLan.get(d.id)
    const highlighted = hoveredId === d.id || focusedId === d.id
    const dimmed = hoveredTail || (hoveredLan && hoveredId !== d.id && !d.is_gateway && hoveredId !== gateway?.id)
    nodes.push({
      id: String(d.id),
      type: 'device',
      position: pos,
      data: {
        device: d,
        ...(merged ? { mergedTailnet: merged } : {}),
        highlighted,
        dimmed,
        pulseKey: pulseKeys[d.id] ?? 0,
      },
      zIndex: hoveredId === d.id ? 30 : d.is_gateway ? 10 : 1,
    } as Node<DeviceNodeData>)
  }

  // Tailnet-only devices (unlinked peers — each its own node with the badge).
  for (const d of tailnetOnly) {
    const pos = positions[d.id] ?? { x: 0, y: 0 }
    const highlighted = hoveredId === d.id || focusedId === d.id
    const dimmed = hoveredLan || (hoveredTail && hoveredId !== d.id)
    nodes.push({
      id: String(d.id),
      type: 'device',
      position: pos,
      data: {
        device: d,
        highlighted,
        dimmed,
        pulseKey: pulseKeys[d.id] ?? 0,
      },
      zIndex: hoveredId === d.id ? 30 : 1,
    } as Node<DeviceNodeData>)
  }

  // Gateway → LAN satellite edges (LAN star).
  if (gateway) {
    const from = centres[gateway.id]
    if (from) {
      for (const d of lanDevices) {
        if (d.id === gateway.id) continue
        const to = centres[d.id]
        if (!to) continue
        const route = routes?.[d.id]
        const h = route && route.length >= 2 ? pickRouteHandles(route) : pickHandles(from, to)
        if (!h) continue
        const others = allCentres.filter((_, i) => {
          const id = [...lanDevices, ...tailnetOnly][i]?.id
          return id !== d.id && id !== gateway.id
        })
        const curve = route
          ? undefined
          : radialCurve(from, to, {
              fromSize: { w: NODE_W, h: NODE_H },
              toSize: { w: NODE_W, h: heights[d.id] ?? NODE_H },
              otherSize,
              others,
            })
        const related = hoveredId === gateway.id || hoveredId === d.id
        edges.push({
          id: `combined-lan-${gateway.id}-${d.id}`,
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
            dimmed: allRelated && !related,
            label: deviceTitle(d),
            ...(route ? { route } : {}),
            ...(curve ? { curve } : {}),
          },
        })
      }
    }
  }

  if (includeHub) {
    // Hub ↔ tailnet-only devices (tailnet star).
    for (const d of tailnetOnly) {
      const to = centres[d.id]
      if (!to) continue
      const route = routes?.[d.id]
      const h =
        route && route.length >= 2
          ? pickRouteHandles(route)
          : pickHandles(hub, to, { w: TAILNET_HUB_W, h: TAILNET_HUB_H }, { w: NODE_W, h: TAILNET_DEVICE_H })
      if (!h) continue
      const others = [...lanDevices, ...tailnetOnly]
        .filter((o) => o.id !== d.id)
        .map((o) => centres[o.id])
        .filter((p): p is { x: number; y: number } => Boolean(p))
      const curve = route
        ? undefined
        : radialCurve(hub, to, {
            fromSize: { w: TAILNET_HUB_W, h: TAILNET_HUB_H },
            toSize: { w: NODE_W, h: TAILNET_DEVICE_H },
            otherSize,
            others,
          })
      const related = hoveredId === d.id || hoveredHub
      edges.push({
        id: `combined-tailnet-${d.id}`,
        source: HUB_NODE_ID,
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
          dimmed: allRelated && !related,
          tone: 'tailnet',
          animated: true,
          label: deviceTitle(d),
          ...(route ? { route } : {}),
          ...(curve ? { curve } : {}),
        },
      })
    }

    // Hub ↔ LAN gateway bridge edge (down the corridor between the two fans).
    if (gateway && gatewayCentre) {
      const route = routes?.[gateway.id]
      const h =
        route && route.length >= 2
          ? pickRouteHandles(route)
          : pickHandles(hub, gatewayCentre, { w: TAILNET_HUB_W, h: TAILNET_HUB_H }, { w: NODE_W, h: NODE_H })
      if (h) {
        const others = allCentres.filter((_, i) => [...lanDevices, ...tailnetOnly][i]?.id !== gateway.id)
        const curve = route
          ? undefined
          : radialCurve(hub, gatewayCentre, {
              fromSize: { w: TAILNET_HUB_W, h: TAILNET_HUB_H },
              toSize: { w: NODE_W, h: NODE_H },
              otherSize,
              others,
            })
        const related = hoveredId === gateway.id || hoveredHub
        edges.push({
          id: `combined-hub-gateway-${gateway.id}`,
          source: HUB_NODE_ID,
          target: String(gateway.id),
          sourceHandle: h.sourceHandle,
          targetHandle: h.targetHandle,
          type: 'lantern',
          selectable: false,
          focusable: false,
          zIndex: 0,
          data: {
            online: tailnetAvailable,
            highlighted: related,
            dimmed: allRelated && !related,
            tone: 'tailnet',
            animated: true,
            label: 'Tailscale',
            ...(route ? { route } : {}),
            ...(curve ? { curve } : {}),
          },
        })
      }
    }
  }

  return { nodes, edges }
}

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

  if (network === 'combined') {
    return buildCombinedGraph(devices, layoutMode, hoveredId, focusedId, pulseKeys, tailscale)
  }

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

function boardErrorText(err: unknown, fallback: string): string {
  const body = (err as { body?: unknown })?.body
  const msg = errorMessage(body, '')
  if (msg) return msg
  if (err instanceof ApiError) {
    if (err.status === 404 || err.status === 501) return '自定义面板接口尚未提供（Phase 4 后端未就绪）'
    if (err.status === 503) return '自定义面板服务未启用'
    if (err.status === 0) return '无法连接后端服务'
  }
  return err instanceof Error && err.message ? err.message : fallback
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
  const toast = useToast()
  const queryClient = useQueryClient()
  const boardsQuery = useBoardsQuery()
  const boards = useMemo(() => boardsQuery.data?.boards ?? [], [boardsQuery.data])
  const [selection, setSelection] = useState<TopologySelection>(readStoredTab)
  const boardId = boardIdOf(selection)
  const activeBoard = useMemo(() => (boardId != null ? boards.find((b) => b.id === boardId) ?? null : null), [boards, boardId])
  const [boardDialog, setBoardDialog] = useState<
    { mode: 'create' } | { mode: 'rename'; board: TopologyBoard } | { mode: 'delete'; board: TopologyBoard } | null
  >(null)
  const [boardTabMenu, setBoardTabMenu] = useState<{ point: { x: number; y: number }; board: TopologyBoard } | null>(null)
  const [boardDialogError, setBoardDialogError] = useState<string | null>(null)
  const [hoveredId, setHoveredId] = useState<number | null>(null)
  const [focusedId, setFocusedId] = useState<number | null>(null)
  const [ctx, setCtx] = useState<ContextState | null>(null)
  // Track which device ids the user has dragged, so refits don't undo manual
  // positions on minor data refreshes.
  const draggedIds = useRef<Set<string>>(new Set())

  const lanDevices = useMemo(() => devices.filter((d) => !isTailnet(d)), [devices])
  const tailnetDevices = useMemo(() => devices.filter((d) => isTailnet(d)), [devices])
  const mergedIds = useMemo(() => mergedTailnetIds(devices), [devices])
  const tailnetOnlyCount = useMemo(
    () => tailnetDevices.filter((d) => !mergedIds.has(d.id)).length,
    [tailnetDevices, mergedIds],
  )
  const isBoardTab = boardId != null
  const network: TopologyTab = selection === 'tailnet' ? 'tailnet' : selection === 'combined' ? 'combined' : 'lan'
  const isCombinedTab = network === 'combined'
  const tabDevices = isBoardTab
    ? lanDevices
    : network === 'tailnet'
      ? tailnetDevices
      : network === 'combined'
        ? devices
        : lanDevices
  const lanOnline = useMemo(() => lanDevices.filter((d) => d.online).length, [lanDevices])
  const tailnetOnline = useMemo(() => tailnetDevices.filter((d) => d.online).length, [tailnetDevices])
  const tailnetAvailable = tailscale ? tailscale.available !== false : undefined
  const tailnetReason = tailscale?.reason || tailscale?.error
  const deviceLinksQuery = useDeviceLinksQuery()
  const linksAvailable = linksFeatureAvailable(devices, Boolean(deviceLinksQuery.isSuccess))
  const linkActions = useDeviceLinkActions()

  const switchTab = useCallback((next: TopologySelection) => {
    setSelection((prev) => (prev === next ? prev : next))
  }, [])

  const { nodes, edges } = useMemo(
    () => (isBoardTab ? { nodes: [], edges: [] } : buildGraph(network, tabDevices, layoutMode, hoveredId, focusedId, pulseKeys, tailscale)),
    [isBoardTab, network, tabDevices, layoutMode, hoveredId, focusedId, pulseKeys, tailscale],
  )

  // Fall back to the LAN tab if the stored board no longer exists (deleted) or
  // the backend does not provide the boards API (404/501/503).
  useEffect(() => {
    if (boardId == null || boardsQuery.isLoading) return
    if (boardsQuery.isError) {
      if (isP3NotReady(boardsQuery.error) || (boardsQuery.error as { status?: number })?.status === 503) {
        setSelection('lan')
        toast.push('自定义面板接口不可用，已切回局域网拓扑', 'info')
      }
      return
    }
    if (!boards.some((b) => b.id === boardId)) {
      setSelection('lan')
      toast.push('上次打开的自定义面板已不存在，已切回局域网拓扑', 'info')
    }
  }, [boardId, boards, boardsQuery.isLoading, boardsQuery.isError, boardsQuery.error, toast])

  // Board dialog mutations.
  const createBoardMutation = useMutation({
    mutationFn: (name: string) => createBoard({ name }),
    onSuccess: (board) => {
      queryClient.setQueryData(queryKeys.boards, (old: { boards: TopologyBoard[]; count: number } | undefined) => {
        if (!old) return { boards: [board], count: 1 }
        return { ...old, boards: [...old.boards.filter((b) => b.id !== board.id), board], count: old.boards.filter((b) => b.id !== board.id).length + 1 }
      })
      void queryClient.invalidateQueries({ queryKey: queryKeys.boards })
      setBoardDialog(null)
      setBoardDialogError(null)
      switchTab(`board:${board.id}` as TopologySelection)
      toast.push(`面板「${board.name}」已创建`, 'success')
    },
    onError: (err) => setBoardDialogError(boardErrorText(err, '创建面板失败')),
  })
  const renameBoardMutation = useMutation({
    mutationFn: ({ id, name }: { id: number; name: string }) => updateBoard(id, { name }),
    onSuccess: (updated) => {
      queryClient.setQueryData(queryKeys.boards, (old: { boards: TopologyBoard[]; count: number } | undefined) => {
        if (!old) return old
        return { ...old, boards: old.boards.map((b) => (b.id === updated.id ? { ...b, ...updated } : b)) }
      })
      void queryClient.invalidateQueries({ queryKey: queryKeys.boards })
      setBoardDialog(null)
      setBoardDialogError(null)
      toast.push(`面板已重命名为「${updated.name}」`, 'success')
    },
    onError: (err) => setBoardDialogError(boardErrorText(err, '重命名失败')),
  })
  const deleteBoardMutation = useMutation({
    mutationFn: (id: number) => deleteBoard(id),
    onSuccess: (_d, id) => {
      queryClient.setQueryData(queryKeys.boards, (old: { boards: TopologyBoard[]; count: number } | undefined) => {
        if (!old) return old
        const list = old.boards.filter((b) => b.id !== id)
        return { boards: list, count: list.length }
      })
      void queryClient.invalidateQueries({ queryKey: queryKeys.boards })
      if (boardId === id) switchTab('lan')
      setBoardDialog(null)
      toast.push('面板已删除', 'success')
    },
    onError: (err) => {
      setBoardDialog(null)
      toast.push(boardErrorText(err, '删除面板失败'), 'warn')
    },
  })

  const openCreateBoard = () => {
    setBoardDialogError(null)
    setBoardDialog({ mode: 'create' })
  }
  const openRenameBoard = (board: TopologyBoard) => {
    setBoardDialogError(null)
    setBoardTabMenu(null)
    setBoardDialog({ mode: 'rename', board })
  }
  const openDeleteBoard = (board: TopologyBoard) => {
    setBoardDialogError(null)
    setBoardTabMenu(null)
    setBoardDialog({ mode: 'delete', board })
  }

  // Drop stale focus/hover if a device disappears or the tab changes.
  useEffect(() => {
    if (focusedId != null && !tabDevices.some((d) => d.id === focusedId)) setFocusedId(null)
    if (
      hoveredId != null &&
      hoveredId !== HUB_HOVER_SENTINEL &&
      !tabDevices.some((d) => d.id === hoveredId)
    ) {
      setHoveredId(null)
    }
  }, [tabDevices, focusedId, hoveredId])

  // Reset transient state and persist the selected tab (incl. custom board).
  useEffect(() => {
    setHoveredId(null)
    setFocusedId(null)
    setCtx(null)
    try {
      window.localStorage.setItem(TAB_STORAGE_KEY, selection)
    } catch {
      /* storage unavailable */
    }
  }, [selection])

  // Refit whenever the tab, layout mode or active device count changes.
  // On the combined tab the rendered node count changes when links merge or
  // split, so use it to trigger a refit as well.
  const deviceCount = isCombinedTab ? nodes.length : tabDevices.length
  // Large topologies get a tighter fit margin so cards stay as readable as
  // possible at the minimum zoom level.
  const fitPadding = deviceCount >= 15 ? 0.05 : 0.16
  const refit = useCallback(() => {
    window.setTimeout(() => void fitView({ padding: fitPadding, duration: 450, maxZoom: 1.1 }), 40)
  }, [fitView, fitPadding])

  useEffect(() => {
    draggedIds.current.clear()
    if (!isBoardTab) refit()
  }, [selection, isBoardTab, layoutMode, deviceCount, refit])

  // Focus a device when requested (notification click / device list jump);
  // jump to the tab that owns it if needed. A request is one-shot: when the
  // target tab is settled we focus once, then tell the parent to clear it.
  const handledFocusKey = useRef<number | null>(null)
  useEffect(() => {
    if (!focusRequest || handledFocusKey.current === focusRequest.key) return
    const target = devices.find((d) => d.id === focusRequest.deviceId)
    if (!target) return
    // On a custom board: LAN devices are all shown, so stay on the board;
    // tailnet nodes are not part of boards, jump to the Tailscale tab.
    if (isBoardTab) {
      const hiddenHere = (activeBoard?.hidden ?? []).includes(String(target.id))
      if (!isTailnet(target) && !hiddenHere) {
        handledFocusKey.current = focusRequest.key
        setFocusedId(target.id)
        onFocusHandled?.(focusRequest.key)
        window.setTimeout(() => {
          void fitView({ nodes: [{ id: String(target.id) }], padding: 0.6, duration: 500, maxZoom: 1.3 })
        }, 60)
        return
      }
      switchTab(isTailnet(target) ? 'tailnet' : 'lan')
      return
    }
    // Combined tab: a linked tailnet record focuses its merged LAN primary node.
    if (network === 'combined') {
      const focusId = combinedFocusTarget(target.id, devices) ?? target.id
      const isCombinedNode = focusId === target.id ? !isTailnet(target) || tailnetAvailable !== false : true
      if (!isCombinedNode) {
        // Tailscale unavailable: tailnet-only nodes are hidden on the combined
        // view, so jump to the Tailscale tab to show the empty/unavailable state.
        switchTab('tailnet')
        return
      }
      handledFocusKey.current = focusRequest.key
      setFocusedId(focusId)
      onFocusHandled?.(focusRequest.key)
      window.setTimeout(() => {
        void fitView({
          nodes: [{ id: String(focusId) }],
          padding: 0.6,
          duration: 500,
          maxZoom: 1.3,
        })
      }, 60)
      return
    }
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
  }, [focusRequest, devices, network, isBoardTab, activeBoard, switchTab, fitView, onFocusHandled, tailnetAvailable])

  const closeCtx = useCallback(() => setCtx(null), [])

  // Touch long-press = right-click on the built-in topology canvases.
  const graphLongPress = useLongPress(({ nodeId, x, y }) => {
    const d = nodeId ? tabDevices.find((t) => String(t.id) === nodeId) : null
    if (!d) {
      setCtx({ point: { x, y }, device: null })
      return
    }
    setFocusedId(d.id)
    setCtx({ point: { x, y }, device: d })
  })

  const deviceMenu = useCallback(
    (device: Device, extraItems: MenuItem[] = []): MenuItem[] => {
      const typeChildren: MenuItem[] = DEVICE_TYPE_OPTIONS.map((t) => ({
        id: `type-${t}`,
        label: deviceMeta(t).label,
        icon: Tag,
        hint: device.type === t ? (device.type_source === 'manual' ? '已手动指定' : '当前') : undefined,
        onSelect: () => onSetType(device, t),
      }))
      const linkItems = buildLinkMenuItems(device, devices, linksAvailable, {
        onViewDevice: (dev) => onViewHistory(dev),
        onUnlink: (lan, tailnet) => void linkActions.unlink(lan, tailnet),
        onLinkTailnet: (tailnet, lan) => void linkActions.link(lan, tailnet),
        onRestoreAuto: (tailnet) => void linkActions.restoreAuto(tailnet),
      }).map((it, i) => (i === 0 ? { ...it, separatorBefore: true } : it))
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
        ...linkItems,
        ...extraItems,
      ]
    },
    [onRename, onWake, onAddPortMapping, onViewHistory, onCopy, onSetType, devices, linksAvailable, linkActions],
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
  const ctxItems = ctxDevice ? deviceMenu(ctxDevice, ctx?.extraItems ?? []) : paneMenu
  const ctxTitle = ctxDevice
    ? deviceTitle(ctxDevice)
    : network === 'tailnet'
      ? 'Tailscale 画布'
      : network === 'combined'
        ? '组合拓扑画布'
        : '局域网画布'

  const isTailnetTab = network === 'tailnet'
  const combinedOnline = useMemo(
    () => lanOnline + tailnetDevices.filter((d) => !mergedIds.has(d.id) && d.online).length,
    [lanOnline, tailnetDevices, mergedIds],
  )
  const combinedDisplayCount = lanDevices.length + tailnetOnlyCount
  const combinedMergedCount = mergedIds.size
  const boardsUnsupported = boardsQuery.isError && isP3NotReady(boardsQuery.error)
  const boardsError = boardsQuery.isError ? boardErrorText(boardsQuery.error, '无法读取自定义面板') : null
  const boardsAvailable = !boardsQuery.isLoading && !boardsQuery.isError
  const showGraph = tabDevices.length > 0
  const showLoadError = !loading && !demo && Boolean(loadError)
  const showLanEmpty = !loading && !demo && !loadError && !isTailnetTab && !isCombinedTab && !isBoardTab && lanDevices.length === 0
  const showTailnetEmpty = !loading && !demo && !loadError && isTailnetTab && tailnetDevices.length === 0
  const showInitialEmpty = !loading && !demo && !loadError && empty && !isTailnetTab && !isBoardTab
  const showBoardMissing =
    isBoardTab && !boardsQuery.isLoading && !boardsQuery.isError && !activeBoard

  return (
    <div className="relative h-full w-full" data-topology-tab={isBoardTab ? 'board' : network} data-topology-selection={selection}>
      {/* Ambient background glows */}
      <div className="pointer-events-none absolute inset-0 overflow-hidden">
        <div className="animate-float-slow absolute -top-32 left-1/4 h-[420px] w-[420px] rounded-full bg-cyan-500/10 blur-[110px]" />
        <div className="absolute top-1/3 -right-24 h-[380px] w-[380px] rounded-full bg-blue-600/10 blur-[120px]" />
        <div className="absolute -bottom-32 left-1/3 h-[360px] w-[360px] rounded-full bg-violet-600/10 blur-[120px]" />
      </div>

      {/* Network tabs (dark glass segmented control) — phone: full-width scrollable strip */}
      <div className="absolute top-2 right-2 left-2 z-10 md:top-3 md:right-auto md:left-1/2 md:-translate-x-1/2">
        <div className="max-w-full md:max-w-[min(92vw,1100px)]">
        <div
          role="tablist"
          aria-label="拓扑网络切换"
          className="glass-strong touch-scroll no-scrollbar flex max-w-full items-center gap-1 overflow-x-auto rounded-full p-1 shadow-[0_12px_40px_-16px_rgba(0,0,0,0.9)]"
          data-testid="topology-tabs"
        >
          {/* Combined LAN + Tailscale view is listed first and is the default tab. */}
          <TabButton
            active={isCombinedTab}
            onClick={() => switchTab('combined')}
            icon={<Layers size={13} />}
            label="组合拓扑"
            badge={`${combinedDisplayCount} · ${combinedOnline} 在线`}
            hint={combinedMergedCount > 0 ? `已合并 ${combinedMergedCount} 对` : undefined}
            tone="combined"
            testId="topology-tab-combined"
          />
          <TabButton
            active={!isTailnetTab && !isCombinedTab && !isBoardTab}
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
          {/* Custom board tabs (hidden when the boards API is not available) */}
          {boardsAvailable &&
            boards.map((b) => {
              const active = selection === `board:${b.id}`
              return (
                <button
                  key={b.id}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  onClick={() => switchTab(`board:${b.id}` as TopologySelection)}
                  onContextMenu={(e) => {
                    e.preventDefault()
                    setBoardTabMenu({ point: { x: e.clientX, y: e.clientY }, board: b })
                  }}
                  title={`${b.name} · 右键重命名 / 删除`}
                  data-testid={`topology-tab-board-${b.id}`}
                  data-board-id={b.id}
                  className={[
                    'flex min-h-8 shrink-0 items-center gap-1.5 rounded-full px-3 py-1.5 text-[12px] transition-all md:min-h-0',
                    active
                      ? 'bg-gradient-to-r from-violet-400/25 to-fuchsia-500/10 text-violet-50 ring-1 ring-violet-300/45'
                      : 'text-slate-400 hover:bg-white/[0.06] hover:text-slate-200',
                  ].join(' ')}
                >
                  <span className={active ? 'text-violet-200' : 'text-slate-500'}>
                    <LayoutDashboard size={13} />
                  </span>
                  <span className="max-w-[120px] truncate font-medium">{b.name}</span>
                </button>
              )
            })}
          {boardsAvailable && (
            <button
              type="button"
              onClick={openCreateBoard}
              data-testid="topology-tab-board-new"
              title="新建自定义面板"
              className="flex min-h-8 shrink-0 items-center gap-1 rounded-full border border-dashed border-white/15 px-2.5 py-1.5 text-[11.5px] text-slate-400 transition-colors hover:border-violet-300/45 hover:bg-violet-400/10 hover:text-violet-100 md:min-h-0"
            >
              <Plus size={12} />
              <span className="whitespace-nowrap">新建面板</span>
            </button>
          )}
        </div>
        </div>
        {boardsQuery.isLoading === false && boardsError && (
          <span
            data-testid="topology-boards-unavailable"
            className="glass ml-2 hidden items-center gap-1 rounded-full px-2.5 py-1 text-[10.5px] text-slate-500 md:inline-flex"
            title={boardsError}
          >
            自定义面板不可用
          </span>
        )}
      </div>

      {showGraph && !isBoardTab && (
        <div className="absolute inset-0 z-[1]" ref={graphLongPress}>
        <ReactFlow
          key={selection}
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
            // Hovering the hub highlights its edges too.
            if (n.type === 'tailnetHub') setHoveredId(HUB_HOVER_SENTINEL)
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
            const hov = edgeHoverId(edge.source)
            setHoveredId(hov)
          }}
          onEdgeClick={() => {}}
          onEdgeMouseLeave={() => setHoveredId(null)}
          className="relative h-full w-full"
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
              const nd = n.data as DeviceNodeData | undefined
              const d = nd?.device
              if (!d) return '#475569'
              if (nd?.mergedTailnet) return '#5eead4'
              if (!d.online) return '#334155'
              if (isTailnet(d)) return TAILNET_COLOR
              return d.is_gateway ? '#67e8f9' : '#60a5fa'
            }}
            nodeStrokeWidth={0}
            nodeBorderRadius={4}
            style={{ width: 168, height: 112 }}
          />
        </ReactFlow>
        </div>
      )}

      {/* Custom board canvas (free placement, saved positions) */}
      {isBoardTab && activeBoard && (
        <BoardCanvas
          key={activeBoard.id}
          board={activeBoard}
          devices={lanDevices}
          layoutMode={layoutMode}
          hoveredId={hoveredId}
          focusedId={focusedId}
          pulseKeys={pulseKeys}
          onHover={setHoveredId}
          onFocus={(id) => setFocusedId((prev) => (prev === id ? null : id))}
          onDoubleClickDevice={(d) => onRename(d)}
          onDeviceContextMenu={(e, d, extra) =>
            setCtx({ point: { x: e.clientX, y: e.clientY }, device: d, extraItems: extra })
          }
          onPaneContextMenu={(point) => setCtx({ point, device: null })}
          onPaneClick={() => {
            setFocusedId(null)
            closeCtx()
          }}
          onEdgeHover={(src) => setHoveredId(src)}
        />
      )}

      {/* Empty device list on a custom board */}
      {isBoardTab && activeBoard && !loading && lanDevices.length === 0 && (
        <div className="absolute inset-0 z-[2] flex items-center justify-center p-6">
          <div className="glass flex max-w-[400px] flex-col items-center gap-2 rounded-2xl px-7 py-7 text-center" data-testid="board-empty-devices">
            <div className="text-[14px] font-semibold text-slate-100">尚未发现局域网设备</div>
            <div className="text-[12px] leading-relaxed text-slate-400">
              面板会展示全部局域网设备；扫描到设备后会自动出现在画布中（已保存的坐标保持不变）。
            </div>
          </div>
        </div>
      )}

      {/* Board loading / missing / unavailable states */}
      {isBoardTab && boardsQuery.isLoading && (
        <div className="absolute inset-0 z-[2] flex items-center justify-center p-6">
          <div className="glass flex items-center gap-2 rounded-2xl px-5 py-4 text-[12.5px] text-slate-300" data-testid="boards-loading">
            <LoaderCircle size={15} className="animate-spin text-cyan-300" /> 正在读取自定义面板…
          </div>
        </div>
      )}
      {(isBoardTab && boardsUnsupported) || showBoardMissing ? (
        <div className="absolute inset-0 z-[2] flex items-center justify-center p-6">
          <div className="glass flex max-w-[420px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center" data-testid="boards-unavailable">
            <div className="flex h-14 w-14 items-center justify-center rounded-full border border-amber-300/30 bg-amber-400/10 text-amber-200">
              <LayoutDashboard size={24} />
            </div>
            <div className="text-[15px] font-semibold text-slate-100">
              {boardsUnsupported ? '自定义面板暂不可用' : '面板不存在'}
            </div>
            <div className="text-[12px] leading-relaxed text-slate-400">
              {boardsUnsupported
                ? '当前后端尚未提供自定义面板接口（或服务未启用），内置「局域网」「Tailscale」拓扑仍可正常使用。'
                : '该面板可能已被删除，已切回局域网拓扑。'}
            </div>
            <button
              type="button"
              onClick={() => switchTab('lan')}
              className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-2 text-[12.5px] text-slate-200 hover:border-cyan-300/35 hover:text-cyan-100"
            >
              <Network size={14} /> 返回局域网拓扑
            </button>
          </div>
        </div>
      ) : null}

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
        <div className="absolute bottom-2 left-1/2 z-10 w-max max-w-[calc(100%-1rem)] -translate-x-1/2 truncate rounded-full border border-amber-300/30 bg-amber-500/15 px-3 py-1.5 text-[11px] text-amber-100 shadow-[0_8px_30px_-10px_rgba(0,0,0,0.8)] backdrop-blur md:bottom-3 md:max-w-none md:px-3.5 md:text-[11.5px]">
          <span className="mr-1.5 inline-block h-1.5 w-1.5 rounded-full bg-amber-300 align-middle" />
          演示数据 · 无法连接后端（仅展示本地示例，不可操作真实设备）
        </div>
      )}

      {/* Hint */}
      {!isBoardTab && (
        <div className="pointer-events-none absolute right-4 bottom-4 z-10 hidden text-[11px] text-slate-500 md:block">
          右键画布 / 节点打开操作菜单 · 双击节点重命名 · 滚轮缩放
        </div>
      )}

      <ContextMenu point={ctx?.point ?? null} items={ctxItems} title={ctxTitle} onClose={closeCtx} />

      {/* Board tab context menu (rename / delete) */}
      <ContextMenu
        point={boardTabMenu?.point ?? null}
        title={boardTabMenu ? `面板：${boardTabMenu.board.name}` : undefined}
        items={
          boardTabMenu
            ? [
                {
                  id: 'board-rename',
                  label: '重命名面板',
                  icon: Pencil,
                  onSelect: () => openRenameBoard(boardTabMenu.board),
                },
                {
                  id: 'board-delete',
                  label: '删除面板',
                  icon: Trash2,
                  danger: true,
                  separatorBefore: true,
                  onSelect: () => openDeleteBoard(boardTabMenu.board),
                },
              ]
            : []
        }
        onClose={() => setBoardTabMenu(null)}
      />

      {/* Board create / rename dialog */}
      {boardDialog && boardDialog.mode !== 'delete' && (
        <BoardDialog
          mode={boardDialog.mode}
          initialName={boardDialog.mode === 'rename' ? boardDialog.board.name : '我的面板'}
          saving={createBoardMutation.isPending || renameBoardMutation.isPending}
          error={boardDialogError}
          onCancel={() => {
            if (createBoardMutation.isPending || renameBoardMutation.isPending) return
            setBoardDialog(null)
            setBoardDialogError(null)
          }}
          onSubmit={(name) => {
            setBoardDialogError(null)
            if (boardDialog.mode === 'create') createBoardMutation.mutate(name)
            else renameBoardMutation.mutate({ id: boardDialog.board.id, name })
          }}
        />
      )}

      {/* Board delete confirmation */}
      {boardDialog && boardDialog.mode === 'delete' && (
        <div
          className="fixed inset-0 z-[900] flex items-center justify-center bg-black/60 p-4 backdrop-blur-sm"
          onMouseDown={(e) => {
            if (e.target === e.currentTarget) setBoardDialog(null)
          }}
          role="dialog"
          aria-modal="true"
          data-testid="board-delete-dialog"
        >
          <div className="glass-strong max-h-[calc(100dvh-1rem)] w-full max-w-[min(400px,calc(100vw-1rem))] overflow-y-auto rounded-2xl p-5">
            <div className="text-[14px] font-semibold text-slate-100">删除面板「{boardDialog.board.name}」？</div>
            <div className="mt-1.5 text-[12px] leading-relaxed text-slate-400">
              删除后，该面板中保存的节点位置将被清除；设备本身与内置拓扑不受影响。
            </div>
            <div className="mt-4 flex items-center justify-end gap-2">
              <button
                type="button"
                onClick={() => setBoardDialog(null)}
                data-testid="board-delete-cancel"
                className="rounded-xl border border-white/10 bg-white/[0.04] px-3.5 py-1.5 text-[12px] text-slate-300 hover:border-white/25 hover:text-slate-100"
              >
                取消
              </button>
              <button
                type="button"
                disabled={deleteBoardMutation.isPending}
                onClick={() => deleteBoardMutation.mutate(boardDialog.board.id)}
                data-testid="board-delete-confirm"
                className="rounded-xl bg-gradient-to-r from-rose-400 to-rose-500 px-4 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-50"
              >
                {deleteBoardMutation.isPending ? '删除中…' : '确认删除'}
              </button>
            </div>
          </div>
        </div>
      )}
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
  tone: 'lan' | 'tailnet' | 'combined'
  testId: string
}) {
  const activeCls =
    tone === 'tailnet'
      ? 'bg-gradient-to-r from-teal-400/25 to-teal-500/10 text-teal-50 ring-1 ring-teal-300/40'
      : tone === 'combined'
        ? 'bg-gradient-to-r from-cyan-400/20 via-teal-400/15 to-teal-500/10 text-teal-50 ring-1 ring-cyan-300/45'
        : 'bg-gradient-to-r from-cyan-400/22 to-blue-500/10 text-cyan-50 ring-1 ring-cyan-300/40'
  const activeIcon = tone === 'tailnet' ? 'text-teal-300' : tone === 'combined' ? 'text-cyan-200' : 'text-cyan-300'
  const activeBadge =
    tone === 'tailnet'
      ? 'bg-teal-400/20 text-teal-100'
      : tone === 'combined'
        ? 'bg-cyan-400/15 text-teal-100'
        : 'bg-cyan-400/20 text-cyan-100'
  return (
    <button
      type="button"
      role="tab"
      aria-selected={active}
      onClick={onClick}
      data-testid={testId}
      className={[
        'flex min-h-8 shrink-0 items-center gap-1.5 rounded-full px-3 py-1.5 text-[12px] transition-all md:min-h-0',
        active ? activeCls : 'text-slate-400 hover:bg-white/[0.06] hover:text-slate-200',
      ].join(' ')}
    >
      <span className={active ? activeIcon : 'text-slate-500'}>{icon}</span>
      <span className="whitespace-nowrap font-medium">{label}</span>
      <span
        className={[
          'whitespace-nowrap rounded-full px-1.5 py-px font-mono text-[10px]',
          active ? activeBadge : 'bg-white/5 text-slate-500',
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
