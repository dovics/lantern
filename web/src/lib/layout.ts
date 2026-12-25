import { Position } from '@xyflow/react'
import type { Device } from '../api/types'

/** Approximate rendered node size (used for layout centring / spacing). */
export const NODE_W = 224
export const NODE_H = 148

/** Tailnet hub card size (flow coordinates), used to centre the hub in grid cells. */
export const TAILNET_HUB_W = 224
export const TAILNET_HUB_H = 96

export type LayoutMode = 'radial' | 'ring' | 'grid'

export const LAYOUT_LABELS: Record<LayoutMode, string> = {
  radial: '放射布局',
  ring: '环形布局',
  grid: '网格布局',
}

export interface LayoutResult {
  /** node top-left positions keyed by device id */
  positions: Record<number, { x: number; y: number }>
  /** node centre points keyed by device id (used for edge handle picking) */
  centres: Record<number, { x: number; y: number }>
}

export interface TailnetLayoutResult extends LayoutResult {
  /** hub card centre (flow coordinates) */
  hub: { x: number; y: number }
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
 * Computes node positions for the LAN topology (callers pass LAN devices only).
 * - radial: gateway at the centre, other devices on wide concentric ellipses.
 * - ring: gateway at the centre, devices on tighter concentric circles.
 * - grid: computed column count, gateway first.
 */
export function layoutDevices(devices: Device[], mode: LayoutMode): LayoutResult {
  const centres: Record<number, { x: number; y: number }> = {}
  if (devices.length === 0) return toResult(centres)

  const gateway = devices.find((d) => d.is_gateway)
  const satellites = gateway ? devices.filter((d) => d.id !== gateway.id) : devices

  if (mode === 'grid') {
    const n = devices.length
    const cols = Math.max(1, Math.ceil(Math.sqrt(Math.max(1, n) * 1.55)))
    const ordered = gateway ? [gateway, ...satellites] : devices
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
    return toResult(centres)
  }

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
    return toResult(centres)
  }

  satellites.forEach((d, i) => {
    const p = points[i] ?? { x: 0, y: 0 }
    centres[d.id] = p
  })
  return toResult(centres)
}

/**
 * Tailscale topology layout: a central hub card (tailnet / MagicDNS / this
 * host's self IP) with peer nodes around it (radial / ring) or after it in a
 * grid. Callers pass tailnet devices only.
 */
export function layoutTailnetDevices(devices: Device[], mode: LayoutMode): TailnetLayoutResult {
  const centres: Record<number, { x: number; y: number }> = {}
  const hub = { x: 0, y: 0 }
  if (devices.length === 0) return { ...toResult(centres), hub }

  if (mode === 'grid') {
    const total = devices.length + 1 // hub first
    const cols = Math.max(1, Math.ceil(Math.sqrt(Math.max(1, total) * 1.55)))
    const rows = Math.ceil(total / cols)
    const gapX = NODE_W + 56
    const gapY = NODE_H + 86
    const cell = (i: number) => ({
      x: Math.round((i % cols - (cols - 1) / 2) * gapX),
      y: Math.round((Math.floor(i / cols) - (rows - 1) / 2) * gapY),
    })
    Object.assign(hub, cell(0))
    devices.forEach((d, i) => {
      centres[d.id] = cell(i + 1)
    })
    return { ...toResult(centres), hub }
  }

  const spacing = NODE_W + 56
  const points =
    mode === 'radial'
      ? concentric(devices.length, 400, 280, spacing)
      : concentric(devices.length, 340, 340, spacing)
  devices.forEach((d, i) => {
    centres[d.id] = points[i] ?? { x: 0, y: 0 }
  })
  return { ...toResult(centres), hub }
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
