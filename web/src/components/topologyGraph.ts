import type { Edge, Node } from '@xyflow/react'
import type { Device, TailscaleSystemStatus } from '../api/types'
import { deviceTitle, isTailnet } from '../lib/deviceMeta'
import { groupTitle, memberTitle, type DeviceGroup } from '../lib/deviceGroups'
import { deviceCardHeight, estimateCardHeight } from '../lib/cardMetrics'
import {
  COMBINED_MERGED_H,
  layoutCombinedDevices,
  layoutDevices,
  layoutTailnetDevices,
  NODE_H,
  NODE_W,
  TAILNET_DEVICE_H,
  TAILNET_HUB_H,
  TAILNET_HUB_W,
  pickHandles,
  pickRouteHandles,
  radialCurve,
  type LayoutMode,
} from '../lib/layout'
import type { DeviceNodeData } from './DeviceNode'
import type { LanternEdgeData } from './LanternEdge'
import type { TailnetHubData } from './TailnetHubNode'

export type TopoNode = Node<DeviceNodeData> | Node<TailnetHubData>

export const HUB_NODE_ID = '__tailnet_hub__'
/** Sentinel hoveredId used while the pointer is over the Tailscale hub card. */
export const HUB_HOVER_SENTINEL = -999

/** Maps an edge source node id back to the hovered device/sentinel id. */
export function edgeHoverId(source: string): number | null {
  if (source === HUB_NODE_ID) return HUB_HOVER_SENTINEL
  const n = Number(source)
  return Number.isFinite(n) ? n : null
}

/**
 * Estimated rendered card height for a LAN merge group node: title (1–2
 * lines), badge row, LAN IP row, second Tailscale IP row on dual-network
 * cards (`includeTailnet`), merged-member IP row, MAC / vendor / type-basis
 * rows and the bottom stats block. Mirrors `DeviceNode` via cardMetrics.ts.
 */
export function lanGroupNodeHeight(g: DeviceGroup, includeTailnet = true): number {
  return estimateCardHeight({
    device: g.device,
    mergedTailnet: includeTailnet ? g.tailnet : null,
    mergedMembers: g.members.map((m) => ({ ip: m.ip, isRandomMac: m.isRandomMac })),
  })
}

/** Node data payload for a LAN merge group (members / aggregated online). */
export function groupNodeFields(g: DeviceGroup, includeTailnet: boolean): Partial<DeviceNodeData> {
  const hasMembers = g.members.length > 0
  return {
    ...(includeTailnet && g.tailnet ? { mergedTailnet: g.tailnet } : {}),
    ...(hasMembers
      ? {
          mergedMembers: g.members.map((m) => ({
            id: m.id,
            title: memberTitle(m),
            ip: m.ip,
            mac: m.mac,
            online: m.online,
            isRandomMac: m.isRandomMac,
            reason: m.merge_reason,
          })),
        }
      : {}),
    ...(hasMembers || g.device.group_online != null ? { groupOnline: g.online } : {}),
  }
}

function lanHubNode(tailscale: TailscaleSystemStatus | undefined, tailnetAll: Device[]): TopoNode {
  const hub = {
    tailnet: tailscale?.tailnet || tailscale?.magic_dns_suffix,
    selfIp: tailscale?.self_ip,
    selfHostname: tailscale?.self_hostname,
    online: tailscale?.online_count ?? tailnetAll.filter((d) => d.online).length,
    count: tailscale?.peer_count ?? tailnetAll.length,
    available: true,
    lastSyncAt: tailscale?.last_sync_at,
  }
  return {
    id: HUB_NODE_ID,
    type: 'tailnetHub',
    position: { x: 0, y: 0 },
    data: hub,
    draggable: false,
    selectable: false,
    focusable: false,
    connectable: false,
    zIndex: 2,
  } as Node<TailnetHubData>
}

function hubNodeAt(
  hub: { x: number; y: number },
  tailscale: TailscaleSystemStatus | undefined,
  tailnetAll: Device[],
): TopoNode {
  const node = lanHubNode(tailscale, tailnetAll)
  node.position = {
    x: Math.round(hub.x - TAILNET_HUB_W / 2),
    y: Math.round(hub.y - TAILNET_HUB_H / 2),
  }
  return node
}

/**
 * Combined LAN + Tailscale topology graph:
 * - gateway ↔ every LAN merge-group node (a group folds the primary LAN
 *   device, its merged random-MAC members and any linked tailnet record into
 *   ONE card);
 * - Tailscale hub ↔ tailnet-only nodes (unlinked tailnet records);
 * - Tailscale hub ↔ dual-network groups (LAN groups linked to a Tailscale
 *   record, `g.tailnet != null`): such a device is both a LAN device and a
 *   Tailscale device, so it connects to the gateway AND the hub.
 * There is deliberately NO gateway ↔ hub edge.
 * Hover/focus/long-press use the anchor id: primary LAN id for a group, the
 * tailnet id for a tailnet-only node.
 */
function buildCombinedGraph(
  groups: DeviceGroup[],
  layoutMode: LayoutMode,
  hoveredId: number | null,
  focusedId: number | null,
  pulseKeys: Record<number, number>,
  tailscale: TailscaleSystemStatus | undefined,
  hideOffline: boolean,
): { nodes: TopoNode[]; edges: Edge<LanternEdgeData>[] } {
  const nodes: TopoNode[] = []
  const edges: Edge<LanternEdgeData>[] = []
  const allLanGroups = groups.filter((g) => !g.isTailnetOnly)
  const allTailOnlyGroups = groups.filter((g) => g.isTailnetOnly)
  const tailnetAll: Device[] = [
    ...allLanGroups.flatMap((g) => g.tailnets),
    ...allTailOnlyGroups.map((g) => g.device),
  ]
  const tailnetAvailable = tailscale ? tailscale.available !== false : true
  // "隐藏已下线设备": drop offline LAN groups (aggregated online = g.online)
  // and offline tailnet-only peers BEFORE layout so the remaining nodes are
  // re-laid out with no overlap. Hub statistics still use the full list.
  const lanGroups = hideOffline ? allLanGroups.filter((g) => g.online) : allLanGroups
  // When Tailscale is unavailable the combined view still shows LAN devices
  // (incl. their merged tailnet info from stored links) but hides the hub and
  // the stale tailnet-only peers.
  const visibleTailOnlyGroups = tailnetAvailable ? allTailOnlyGroups : []
  const tailnetOnlyGroups = hideOffline ? visibleTailOnlyGroups.filter((g) => g.online) : visibleTailOnlyGroups
  const tailnetOnly = tailnetOnlyGroups.map((g) => g.device)
  if (lanGroups.length === 0 && tailnetOnlyGroups.length === 0) return { nodes, edges }

  const hasTailnetLinks = lanGroups.some((g) => g.tailnet != null)
  const includeHub = tailnetAvailable && (tailnetOnly.length > 0 || hasTailnetLinks)

  const heights: Record<number, number> = {}
  let maxH = NODE_H
  for (const g of lanGroups) {
    const h = lanGroupNodeHeight(g, true)
    heights[g.device.id] = h
    maxH = Math.max(maxH, h)
  }
  for (const g of tailnetOnlyGroups) {
    const h = deviceCardHeight(g.device)
    heights[g.device.id] = h
    maxH = Math.max(maxH, h)
  }

  const lanDevices = lanGroups.map((g) => g.device)
  const gateway = lanDevices.find((d) => d.is_gateway) ?? null
  const { positions, centres, routes, hubRoutes, hub } = layoutCombinedDevices(lanDevices, tailnetOnly, layoutMode, {
    includeHub,
    heights,
    linkedGroupIds: lanGroups.filter((g) => g.tailnet != null && g.device.id !== gateway?.id).map((g) => g.device.id),
  })
  const linkedGroups = lanGroups.filter((g) => g.tailnet != null && g.device.id !== gateway?.id)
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
    nodes.push(hubNodeAt(hub, tailscale, tailnetAll))
  }

  // LAN merge groups (one node per group; member/tailnet info lives in `data`).
  for (const g of lanGroups) {
    const d = g.device
    const pos = positions[d.id] ?? { x: 0, y: 0 }
    const highlighted = hoveredId === d.id || focusedId === d.id
    const dimmed = hoveredTail || (hoveredLan && hoveredId !== d.id && !d.is_gateway && hoveredId !== gateway?.id)
    nodes.push({
      id: String(d.id),
      type: 'device',
      position: pos,
      data: {
        device: d,
        ...groupNodeFields(g, true),
        highlighted,
        dimmed,
        pulseKey: pulseKeys[d.id] ?? 0,
      },
      zIndex: hoveredId === d.id ? 30 : d.is_gateway ? 10 : 1,
    } as Node<DeviceNodeData>)
  }

  // Tailnet-only devices (unlinked peers — each its own node with the badge).
  for (const g of tailnetOnlyGroups) {
    const d = g.device
    const pos = positions[d.id] ?? { x: 0, y: 0 }
    const highlighted = hoveredId === d.id || focusedId === d.id
    const dimmed = hoveredLan || (hoveredTail && hoveredId !== d.id)
    nodes.push({
      id: String(d.id),
      type: 'device',
      position: pos,
      data: {
        device: d,
        ...groupNodeFields(g, true),
        highlighted,
        dimmed,
        pulseKey: pulseKeys[d.id] ?? 0,
      },
      zIndex: hoveredId === d.id ? 30 : 1,
    } as Node<DeviceNodeData>)
  }

  // Gateway → LAN group edges (LAN star).
  if (gateway) {
    const from = centres[gateway.id]
    if (from) {
      for (const g of lanGroups) {
        const d = g.device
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
              fromSize: { w: NODE_W, h: heights[gateway.id] ?? NODE_H },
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
            online: g.online,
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
    for (const g of tailnetOnlyGroups) {
      const d = g.device
      const to = centres[d.id]
      if (!to) continue
      const route = routes?.[d.id]
      const toH = heights[d.id] ?? TAILNET_DEVICE_H
      const h =
        route && route.length >= 2
          ? pickRouteHandles(route)
          : pickHandles(hub, to, { w: TAILNET_HUB_W, h: TAILNET_HUB_H }, { w: NODE_W, h: toH })
      if (!h) continue
      const others = [...lanDevices, ...tailnetOnly]
        .filter((o) => o.id !== d.id)
        .map((o) => centres[o.id])
        .filter((p): p is { x: number; y: number } => Boolean(p))
      const curve = route
        ? undefined
        : radialCurve(hub, to, {
            fromSize: { w: TAILNET_HUB_W, h: TAILNET_HUB_H },
            toSize: { w: NODE_W, h: toH },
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
          online: g.online,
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

    // Hub ↔ dual-network groups (LAN group linked to a Tailscale record):
    // the device is both a LAN device and a Tailscale device, so it gets a
    // tailnet edge to the hub in addition to its gateway edge.
    for (const g of linkedGroups) {
      const d = g.device
      const to = centres[d.id]
      if (!to) continue
      const route = layoutMode === 'grid' ? hubRoutes?.[d.id] : undefined
      const toH = heights[d.id] ?? COMBINED_MERGED_H
      const h =
        route && route.length >= 2
          ? pickRouteHandles(route)
          : pickHandles(hub, to, { w: TAILNET_HUB_W, h: TAILNET_HUB_H }, { w: NODE_W, h: toH })
      if (!h) continue
      const others = [...lanDevices, ...tailnetOnly]
        .filter((o) => o.id !== d.id)
        .map((o) => centres[o.id])
        .filter((p): p is { x: number; y: number } => Boolean(p))
      const curve = route
        ? undefined
        : radialCurve(hub, to, {
            fromSize: { w: TAILNET_HUB_W, h: TAILNET_HUB_H },
            toSize: { w: NODE_W, h: toH },
            otherSize,
            others,
          })
      const related = hoveredId === d.id || hoveredHub
      edges.push({
        id: `combined-hub-group-${d.id}`,
        source: HUB_NODE_ID,
        target: String(d.id),
        sourceHandle: h.sourceHandle,
        targetHandle: h.targetHandle,
        type: 'lantern',
        selectable: false,
        focusable: false,
        zIndex: 0,
        data: {
          online: g.online || g.tailnet?.online === true,
          highlighted: related,
          dimmed: allRelated && !related,
          tone: 'tailnet',
          animated: true,
          label: g.tailnet && g.tailnets.length <= 1
            ? `Tailscale · ${deviceTitle(d)}`
            : `Tailscale ×${Math.max(1, g.tailnets.length)} · ${deviceTitle(d)}`,
          ...(route ? { route } : {}),
          ...(curve ? { curve } : {}),
        },
      })
    }
  }
  return { nodes, edges }
}

export interface BuildGraphOptions {
  /**
   * "隐藏已下线设备": filter offline groups/devices out BEFORE layout (so the
   * remaining nodes re-lay out with no overlap) and drop their edges. Applies
   * to the built-in lan / tailnet / combined tabs; custom boards do not use
   * buildGraph.
   */
  hideOffline?: boolean
}

export function buildGraph(
  network: 'lan' | 'tailnet' | 'combined',
  groups: DeviceGroup[],
  layoutMode: LayoutMode,
  hoveredId: number | null,
  focusedId: number | null,
  pulseKeys: Record<number, number>,
  tailscale: TailscaleSystemStatus | undefined,
  options: BuildGraphOptions = {},
): { nodes: TopoNode[]; edges: Edge<LanternEdgeData>[] } {
  const nodes: TopoNode[] = []
  const edges: Edge<LanternEdgeData>[] = []
  const hideOffline = options.hideOffline === true

  if (network === 'combined') {
    return buildCombinedGraph(groups, layoutMode, hoveredId, focusedId, pulseKeys, tailscale, hideOffline)
  }

  if (network === 'tailnet') {
    const tailnetDevicesAll: Device[] = groups.flatMap((g) => (g.isTailnetOnly ? [g.device] : g.tailnets))
    const groupByTailnet = new Map<number, DeviceGroup>()
    for (const g of groups) {
      if (g.isTailnetOnly) continue
      for (const t of g.tailnets) groupByTailnet.set(t.id, g)
    }
    if (tailnetDevicesAll.length === 0) return { nodes, edges }
    // Filter offline tailnet records before layout; the hub card stays.
    const tailnetDevices = hideOffline ? tailnetDevicesAll.filter((d) => d.online) : tailnetDevicesAll
    const linkedNames = new Map<number, string>()
    for (const d of tailnetDevices) {
      const linkedGroup = groupByTailnet.get(d.id)
      if (linkedGroup && linkedGroup.isMergedGroup) linkedNames.set(d.id, groupTitle(linkedGroup))
    }
    const heights: Record<number, number> = {}
    let maxH = TAILNET_DEVICE_H
    for (const d of tailnetDevices) {
      const h = deviceCardHeight(d, { linkedGroupName: linkedNames.get(d.id) })
      heights[d.id] = h
      maxH = Math.max(maxH, h)
    }
    const otherSize = { w: NODE_W, h: maxH }
    const { positions, centres, hub, routes } = layoutTailnetDevices(tailnetDevices, layoutMode, { heights })
    const allRelated = hoveredId != null

    // Hub count/online stats reflect ALL tailnet records, not just the visible ones.
    nodes.push(hubNodeAt(hub, tailscale, tailnetDevicesAll))

    const tailnetHovered = hoveredId != null && tailnetDevices.some((d) => d.id === hoveredId)
    for (const d of tailnetDevices) {
      const pos = positions[d.id] ?? { x: 0, y: 0 }
      const linkedGroup = groupByTailnet.get(d.id)
      nodes.push({
        id: String(d.id),
        type: 'device',
        position: pos,
        data: {
          device: d,
          ...(linkedGroup && linkedGroup.isMergedGroup ? { linkedGroupName: groupTitle(linkedGroup) } : {}),
          highlighted: hoveredId === d.id || focusedId === d.id,
          dimmed: hoveredId != null && hoveredId !== d.id,
          pulseKey: pulseKeys[d.id] ?? 0,
        },
        zIndex: hoveredId === d.id ? 30 : 1,
      } as Node<DeviceNodeData>)

      const to = centres[d.id]
      if (!to) continue
      const route = routes?.[d.id]
      const toH = heights[d.id] ?? TAILNET_DEVICE_H
      const h =
        route && route.length >= 2
          ? pickRouteHandles(route)
          : pickHandles(hub, to, { w: TAILNET_HUB_W, h: TAILNET_HUB_H }, { w: NODE_W, h: toH })
      if (!h) continue
      const others = tailnetDevices
        .filter((o) => o.id !== d.id)
        .map((o) => centres[o.id])
        .filter((p): p is { x: number; y: number } => Boolean(p))
      const curve = route
        ? undefined
        : radialCurve(hub, to, {
            fromSize: { w: TAILNET_HUB_W, h: TAILNET_HUB_H },
            toSize: { w: NODE_W, h: toH },
            otherSize,
            others,
          })
      const related = hoveredId === d.id
      edges.push({
        id: `tailnet-edge-${d.id}`,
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

  // --- LAN topology (one node per merge group) ---
  const allLanGroups = groups.filter((g) => !g.isTailnetOnly)
  // "隐藏已下线设备": drop offline LAN groups (aggregated online = g.online)
  // BEFORE layout so the remaining nodes are re-laid out with no overlap, and
  // no gateway edge is created for a hidden group.
  const lanGroups = hideOffline ? allLanGroups.filter((g) => g.online) : allLanGroups
  const lanDevices = lanGroups.map((g) => g.device)
  const groupOf = new Map<number, DeviceGroup>()
  for (const g of lanGroups) groupOf.set(g.device.id, g)
  const heights: Record<number, number> = {}
  for (const g of lanGroups) heights[g.device.id] = lanGroupNodeHeight(g, false)
  const maxH = Math.max(NODE_H, ...Object.values(heights))
  const { positions, centres, routes } = layoutDevices(lanDevices, layoutMode, { heights })
  const gateway = lanDevices.find((d) => d.is_gateway)

  for (const g of lanGroups) {
    const d = g.device
    const pos = positions[d.id] ?? { x: 0, y: 0 }
    nodes.push({
      id: String(d.id),
      type: 'device',
      position: pos,
      data: {
        device: d,
        ...groupNodeFields(g, false),
        highlighted: hoveredId === d.id || focusedId === d.id,
        dimmed: hoveredId != null && hoveredId !== d.id && !d.is_gateway && hoveredId !== gateway?.id,
        pulseKey: pulseKeys[d.id] ?? 0,
      },
      zIndex: hoveredId === d.id ? 30 : d.is_gateway ? 10 : 1,
    } as Node<DeviceNodeData>)
  }

  if (gateway) {
    for (const g of lanGroups) {
      const d = g.device
      if (d.id === gateway.id) continue
      const from = centres[gateway.id]
      const to = centres[d.id]
      if (!from || !to) continue
      const route = routes?.[d.id]
      const h = route && route.length >= 2 ? pickRouteHandles(route) : pickHandles(from, to)
      if (!h) continue
      const others = lanDevices
        .filter((o) => o.id !== d.id && o.id !== gateway.id)
        .map((o) => centres[o.id])
        .filter((p): p is { x: number; y: number } => Boolean(p))
      const curve = route
        ? undefined
        : radialCurve(from, to, {
            fromSize: { w: NODE_W, h: heights[gateway.id] ?? NODE_H },
            toSize: { w: NODE_W, h: heights[d.id] ?? NODE_H },
            otherSize: { w: NODE_W, h: maxH },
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
          online: g.online || g.device.online,
          highlighted: related,
          dimmed: hoveredId != null && !related,
          label: deviceTitle(d),
          ...(route ? { route } : {}),
          ...(curve ? { curve } : {}),
        },
      })
    }
  }
  void groupOf
  return { nodes, edges }
}

/** True when a device is a tailnet record (helper for callers). */
export { isTailnet }
