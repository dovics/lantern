import { BaseEdge, type Edge, type EdgeProps } from '@xyflow/react'
import { smoothRoutePath } from '../lib/layout'

export interface LanternEdgeData extends Record<string, unknown> {
  online: boolean
  highlighted?: boolean
  dimmed?: boolean
  label?: string
  /** 'tailnet' renders a dashed teal link (Tailscale overlay, not LAN). */
  tone?: 'lan' | 'tailnet'
  /**
   * Explicit orthogonal route (flow coordinates) for grid layout, where edges
   * travel through the gutters between cells. When present the edge is drawn
   * as a smooth Catmull-Rom curve fitted through the route points.
   */
  route?: { x: number; y: number }[]
  /** perpendicular bow (px) for radial/ring bezier edges, capped by node clearance */
  bow?: number
  /**
   * Exact radial curve geometry (flow coordinates) computed by the layout so
   * the rendered path matches the overlap self-check (`radialCurve`).
   */
  curve?: { source: { x: number; y: number }; c1: { x: number; y: number }; c2: { x: number; y: number }; target: { x: number; y: number } }
}

export type LanternEdgeType = Edge<LanternEdgeData, 'lantern'>

/**
 * Radial/ring curve fallback (when no precomputed `curve` is passed): leaves
 * both handles along the ray between them, with a perpendicular bow.
 */
function radialBezierPath(
  sourceX: number,
  sourceY: number,
  targetX: number,
  targetY: number,
  bow: number,
): string {
  const dx = targetX - sourceX
  const dy = targetY - sourceY
  const dist = Math.hypot(dx, dy)
  if (dist < 0.5) return `M ${sourceX},${sourceY} L ${targetX},${targetY}`
  const ux = dx / dist
  const uy = dy / dist
  const nx = -uy
  const ny = ux
  const pull = Math.min(dist * 0.45, 260)
  const c1x = sourceX + ux * pull + nx * bow
  const c1y = sourceY + uy * pull + ny * bow
  const c2x = targetX - ux * pull + nx * bow
  const c2y = targetY - uy * pull + ny * bow
  const f = (n: number) => n.toFixed(1)
  return `M ${f(sourceX)},${f(sourceY)} C ${f(c1x)},${f(c1y)} ${f(c2x)},${f(c2y)} ${f(targetX)},${f(targetY)}`
}

/** Smooth Catmull-Rom curve fitted through an explicit grid route. */
function getRoutePath(route: { x: number; y: number }[]): string {
  return smoothRoutePath(route)
}

/** Anchors an explicit route to the real handle coordinates (cards may be taller than NODE_H). */
function anchorRoute(
  route: { x: number; y: number }[],
  sourceX: number,
  sourceY: number,
  targetX: number,
  targetY: number,
): { x: number; y: number }[] {
  const pts = route.map((p) => ({ x: p.x, y: p.y }))
  pts[0] = { x: sourceX, y: sourceY }
  pts[1] = { x: pts[1].x, y: sourceY }
  pts[pts.length - 1] = { x: targetX, y: targetY }
  pts[pts.length - 2] = { x: pts[pts.length - 2].x, y: targetY }
  return pts
}

/**
 * Custom topology edge.
 * - online: solid cyan/blue curve with an animated "flow" dash overlay.
 * - offline: dashed slate line, no animation.
 * - highlighted: brighter + thicker when hovering either endpoint.
 * All layouts render smooth cubic bezier curves: radial/ring layouts use a
 * gently bowed bezier leaving each handle along the ray (`data.curve`); grid
 * layout fits a Catmull-Rom curve through the gutter route (`data.route`).
 * Neither passes through another node card.
 */
export function LanternEdge({
  id,
  sourceX,
  sourceY,
  targetX,
  targetY,
  data,
}: EdgeProps<LanternEdgeType>) {
  const online = data?.online ?? false
  const highlighted = data?.highlighted ?? false
  const dimmed = data?.dimmed ?? false
  const tailnet = data?.tone === 'tailnet'

  const route = data?.route
  let edgePath: string
  if (route && route.length >= 2) {
    edgePath = getRoutePath(anchorRoute(route, sourceX, sourceY, targetX, targetY))
  } else if (data?.curve) {
    const c = data.curve
    const f = (n: number) => n.toFixed(1)
    edgePath = `M ${f(c.source.x)},${f(c.source.y)} C ${f(c.c1.x)},${f(c.c1.y)} ${f(c.c2.x)},${f(c.c2.y)} ${f(c.target.x)},${f(c.target.y)}`
  } else {
    const bow = data?.bow ?? 40
    edgePath = radialBezierPath(sourceX, sourceY, targetX, targetY, bow)
  }

  const baseColor = tailnet
    ? online
      ? highlighted
        ? '#99f6e4'
        : '#2dd4bf'
      : '#475569'
    : online
      ? highlighted
        ? '#7dd3fc'
        : '#38bdf8'
      : '#475569'
  const opacity = dimmed ? 0.18 : online ? (highlighted ? 1 : 0.72) : 0.55
  const width = highlighted ? 2.2 : online ? 1.4 : 1.1

  return (
    <>
      {/* Soft glow underlay for online edges */}
      {online && !dimmed && (
        <path
          d={edgePath}
          fill="none"
          stroke={tailnet ? '#14b8a6' : highlighted ? '#22d3ee' : '#3b82f6'}
          strokeWidth={highlighted ? 9 : 6}
          strokeOpacity={highlighted ? 0.28 : 0.12}
          strokeLinecap="round"
          strokeLinejoin="round"
          className="pointer-events-none"
          style={{ filter: 'blur(4px)' }}
        />
      )}
      <BaseEdge
        id={id}
        path={edgePath}
        style={{
          stroke: baseColor,
          strokeWidth: width,
          strokeOpacity: opacity,
          strokeDasharray: tailnet ? (online ? '2 6' : '3 8') : online ? undefined : '5 7',
          strokeLinecap: 'round',
          strokeLinejoin: 'round',
          transition: 'stroke 160ms ease, stroke-width 160ms ease, stroke-opacity 160ms ease',
        }}
      />
      {/* Flowing light pulse on online edges */}
      {online && !dimmed && (
        <path
          d={edgePath}
          fill="none"
          stroke={tailnet ? '#ccfbf1' : highlighted ? '#e0f2fe' : '#a5f3fc'}
          strokeWidth={highlighted ? 2.6 : 1.8}
          strokeOpacity={highlighted ? 0.95 : 0.75}
          strokeLinecap="round"
          strokeLinejoin="round"
          strokeDasharray="4 20"
          className="lantern-edge-flow pointer-events-none"
          style={{ animation: 'flow 1.1s linear infinite' }}
        />
      )}
    </>
  )
}
