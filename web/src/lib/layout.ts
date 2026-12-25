import { Position } from '@xyflow/react'
import type { Device } from '../api/types'
import { isTailnet } from './deviceMeta'

/** Approximate rendered node size (used for layout centring / spacing). */
export const NODE_W = 224
export const NODE_H = 148

/** Tailnet zone hub card size (flow coordinates). */
export const TAILNET_HUB_W = 168
export const TAILNET_HUB_H = 60
/** Node id used for the non-interactive Tailscale zone backdrop node. */
export const TAILNET_ZONE_ID = 'tailnet-zone'

export type LayoutMode = 'radial' | 'ring' | 'grid'

export const LAYOUT_LABELS: Record<LayoutMode, string> = {
  radial: '放射布局',
  ring: '环形布局',
  grid: '网格布局',
}

/** Separate region holding Tailscale tailnet nodes (flow coordinates). */
export interface TailnetZone {
  /** zone top-left */
  x: number
  y: number
  width: number
  height: number
  /** hub card centre */
  hub: { x: number; y: number }
  /** tailnet node centres (for dashed links from the hub) */
  nodes: { id: number; x: number; y: number; online: boolean }[]
  count: number
  online: number
}

export interface LayoutResult {
  /** node top-left positions keyed by device id */
  positions: Record<number, { x: number; y: number }>
  /** node centre points keyed by device id (used for edge handle picking) */
  centres: Record<number, { x: number; y: number }>
  /** present when there is at least one tailnet device */
  tailnet?: TailnetZone
}

function toResult(centres: Record<number, { x: number; y: number }>): LayoutResult {
  const positions: Record<number, { x: number; y: number }> = {}
  for (const key of Object.keys(centres)) {
    const id = Number(key)
    const c = centres[id]
    positions[id] = { x: Math.round(c.x - NODE_W / 2), y: Math.round(c.y - NODE_H / 2) }
  }
  return { positions, centres }
}

function ellipsePerimeter(a: number, b: number): number {
  // Ramanujan approximation
  return Math.PI * (3 * (a + b) - Math.sqrt((3 * a + b) * (a + 3 * b)))
}

function perimeter(a: number, b: number): number {
  // For a circle the exact perimeter is 2πr; the approximation is close enough.
  return ellipsePerimeter(a, b)
}

/**
 * Distributes `count` items on concentric ellipses (rx*k, ry*k) so that
 * neighbouring nodes never overlap. Returns centre points.
 */
function concentric(
  count: number,
  rx: number,
  ry: number,
  spacing: number,
  startAngle = -Math.PI / 2,
): { x: number; y: number }[] {
  const out: { x: number; y: number }[] = []
  if (count <= 0) return out
  let remaining = count
  let ring = 1
  while (remaining > 0) {
    const a = rx * ring
    const b = ry * ring
    const cap = Math.max(1, Math.floor(perimeter(a, b) / spacing))
    const take = Math.min(remaining, cap)
    for (let i = 0; i < take; i++) {
      // Offset odd rings by half a slot so rings interleave visually.
      const offset = ring % 2 === 0 ? Math.PI / take : 0
      const angle = startAngle + offset + (2 * Math.PI * i) / take
      out.push({ x: Math.round(Math.cos(angle) * a), y: Math.round(Math.sin(angle) * b) })
    }
    remaining -= take
    ring++
  }
  return out
}

/**
 * Computes node positions for the topology without overlaps.
 * - radial: gateway at the centre, other devices on wide concentric ellipses.
 * - ring: gateway at the centre, devices on tighter concentric circles.
 * - grid: computed column count, gateway first.
 */
export function layoutDevices(devices: Device[], mode: LayoutMode): LayoutResult {
  const centres: Record<number, { x: number; y: number }> = {}
  if (devices.length === 0) return toResult(centres)

  // LAN devices and Tailscale tailnet nodes are laid out separately: LAN keeps
  // the existing radial/ring/grid around the gateway; tailnet nodes get their
  // own zone (a labelled panel with a hub) to the right, so the two networks
  // are never mixed up.
  const lan = devices.filter((d) => !isTailnet(d))
  const tail = devices.filter((d) => isTailnet(d))

  const gateway = lan.find((d) => d.is_gateway)
  const satellites = gateway ? lan.filter((d) => d.id !== gateway.id) : lan

  if (mode === 'grid') {
    const n = lan.length
    if (n > 0) {
      const cols = Math.max(1, Math.ceil(Math.sqrt(Math.max(1, n) * 1.55)))
      const ordered = gateway ? [gateway, ...satellites] : lan
      const gapX = NODE_W + 56
      // Extra vertical room: nodes can grow ~1 line taller (classification hint)
      // and the hover quick-action bar floats just below each card.
      const gapY = NODE_H + 86
      ordered.forEach((d, i) => {
        const col = i % cols
        const row = Math.floor(i / cols)
        centres[d.id] = {
          x: Math.round((col - (cols - 1) / 2) * gapX),
          y: Math.round((row - (Math.ceil(ordered.length / cols) - 1) / 2) * gapY),
        }
      })
    }
  } else {
    if (gateway) centres[gateway.id] = { x: 0, y: 0 }

    const spacing = NODE_W + 56
    let points: { x: number; y: number }[]
    if (mode === 'radial') {
      // First ring starts far enough from the gateway node.
      points = concentric(satellites.length, 400, 280, spacing)
    } else {
      points = concentric(satellites.length, 320, 320, spacing)
    }

    if (!gateway && satellites.length === 1) {
      centres[satellites[0].id] = { x: 0, y: 0 }
    } else {
      satellites.forEach((d, i) => {
        const p = points[i] ?? { x: 0, y: 0 }
        centres[d.id] = p
      })
    }
  }

  let tailnet: TailnetZone | undefined
  if (tail.length > 0) {
    const cols = Math.max(1, Math.ceil(Math.sqrt(tail.length * 1.5)))
    const rows = Math.ceil(tail.length / cols)
    const gapX = NODE_W + 56
    const gapY = NODE_H + 86
    const headerH = 56
    const pad = 28
    // Rough rendered height of one card (incl. classification hint lines),
    // leaves room for the floating hover bar without colliding with the next row.
    const nodeBoxH = NODE_H + 48
    const gridW = (cols - 1) * gapX + NODE_W
    const gridH = (rows - 1) * gapY + nodeBoxH
    const hubGap = 48
    const zoneW = pad + TAILNET_HUB_W + hubGap + gridW + pad
    const zoneH = headerH + pad + gridH + pad

    let zoneX = 0
    let zoneY = 0
    const lanCentres = Object.values(centres)
    if (lanCentres.length > 0) {
      let maxX = -Infinity
      let minY = Infinity
      let maxY = -Infinity
      for (const c of lanCentres) {
        maxX = Math.max(maxX, c.x + NODE_W / 2)
        minY = Math.min(minY, c.y - NODE_H / 2)
        maxY = Math.max(maxY, c.y + NODE_H / 2)
      }
      zoneX = Math.round(maxX + 140)
      zoneY = Math.round((minY + maxY) / 2 - zoneH / 2)
    }

    const gridLeft = zoneX + pad + TAILNET_HUB_W + hubGap
    const gridTop = zoneY + headerH + pad
    const nodeCentres: TailnetZone['nodes'] = []
    tail.forEach((d, i) => {
      const col = i % cols
      const row = Math.floor(i / cols)
      const c = {
        x: Math.round(gridLeft + NODE_W / 2 + col * gapX),
        y: Math.round(gridTop + nodeBoxH / 2 + row * gapY),
      }
      centres[d.id] = c
      nodeCentres.push({ id: d.id, x: c.x, y: c.y, online: d.online })
    })
    tailnet = {
      x: zoneX,
      y: zoneY,
      width: zoneW,
      height: zoneH,
      hub: { x: Math.round(zoneX + pad + TAILNET_HUB_W / 2), y: Math.round(gridTop + gridH / 2) },
      nodes: nodeCentres,
      count: tail.length,
      online: tail.filter((d) => d.online).length,
    }
  }

  return { ...toResult(centres), tailnet }
}

export interface HandlePair {
  sourceHandle: string
  targetHandle: string
}

/**
 * Picks the nearest side handle on each node for an edge between two centres.
 * Nodes expose hidden handles with ids "top" | "right" | "bottom" | "left".
 */
export function pickHandles(
  from: { x: number; y: number },
  to: { x: number; y: number },
): HandlePair & { sourcePosition: Position; targetPosition: Position } {
  const dx = to.x - from.x
  const dy = to.y - from.y
  if (Math.abs(dx) >= Math.abs(dy)) {
    return dx >= 0
      ? {
          sourceHandle: 'right',
          targetHandle: 'left-target',
          sourcePosition: Position.Right,
          targetPosition: Position.Left,
        }
      : {
          sourceHandle: 'left',
          targetHandle: 'right-target',
          sourcePosition: Position.Left,
          targetPosition: Position.Right,
        }
  }
  return dy >= 0
    ? {
        sourceHandle: 'bottom',
        targetHandle: 'top-target',
        sourcePosition: Position.Bottom,
        targetPosition: Position.Top,
      }
    : {
        sourceHandle: 'top',
        targetHandle: 'bottom-target',
        sourcePosition: Position.Top,
        targetPosition: Position.Bottom,
      }
}
