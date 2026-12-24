import { Position } from '@xyflow/react'
import type { Device } from '../api/types'

/** Approximate rendered node size (used for layout centring). */
export const NODE_W = 220
export const NODE_H = 112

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

function toResult(centres: Record<number, { x: number; y: number }>): LayoutResult {
  const positions: Record<number, { x: number; y: number }> = {}
  for (const key of Object.keys(centres)) {
    const id = Number(key)
    const c = centres[id]
    positions[id] = { x: c.x - NODE_W / 2, y: c.y - NODE_H / 2 }
  }
  return { positions, centres }
}

/**
 * Computes node positions for the topology.
 * - radial: gateway at the centre, other devices on a wide ellipse around it.
 * - ring: gateway at the centre, devices on a tighter circle.
 * - grid: simple 3-column grid, gateway first.
 */
export function layoutDevices(devices: Device[], mode: LayoutMode): LayoutResult {
  const centres: Record<number, { x: number; y: number }> = {}
  if (devices.length === 0) return toResult(centres)

  const gateway = devices.find((d) => d.is_gateway)
  const satellites = devices.filter((d) => d !== gateway)

  if (mode === 'grid') {
    const cols = Math.min(3, Math.max(1, devices.length))
    const ordered = gateway ? [gateway, ...satellites] : devices
    ordered.forEach((d, i) => {
      const col = i % cols
      const row = Math.floor(i / cols)
      centres[d.id] = { x: col * 290 - ((cols - 1) * 290) / 2, y: row * 170 - 80 }
    })
    return toResult(centres)
  }

  if (gateway) centres[gateway.id] = { x: 0, y: 0 }

  const rx = mode === 'radial' ? 480 : 360
  const ry = mode === 'radial' ? 310 : 360
  const n = satellites.length
  const start = -Math.PI / 2

  satellites.forEach((d, i) => {
    if (!gateway && n === 1) {
      centres[d.id] = { x: 0, y: 0 }
      return
    }
    // Distribute evenly around the ring, starting at the top (12 o'clock).
    const angle = start + (2 * Math.PI * i) / n
    centres[d.id] = {
      x: Math.round(Math.cos(angle) * rx),
      y: Math.round(Math.sin(angle) * ry),
    }
  })
  return toResult(centres)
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
