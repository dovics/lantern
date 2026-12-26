import { BaseEdge, type Edge, type EdgeProps } from '@xyflow/react'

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
   * as a rounded polyline instead of a bezier curve.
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
 * Radial/ring curve: leaves both handles along the ray between them, with a
 * small perpendicular bow (capped by the clearance to neighbouring cards).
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
  const pull = Math.min(dist * 0.4, 220)
  const c1x = sourceX + ux * pull + nx * bow
  const c1y = sourceY + uy * pull + ny * bow
  const c2x = targetX - ux * pull + nx * bow
  const c2y = targetY - uy * pull + ny * bow
  const f = (n: number) => n.toFixed(1)
  return `M ${f(sourceX)},${f(sourceY)} C ${f(c1x)},${f(c1y)} ${f(c2x)},${f(c2y)} ${f(targetX)},${f(targetY)}`
}

/** Rounded polyline path for explicit grid routes. */
function getRoutePath(route: { x: number; y: number }[], radius = 18): string {
  if (route.length < 2) return ''
  const parts: string[] = [`M ${route[0].x},${route[0].y}`]
  for (let i = 1; i < route.length - 1; i++) {
    const prev = route[i - 1]
    const cur = route[i]
    const next = route[i + 1]
    const lenIn = Math.hypot(cur.x - prev.x, cur.y - prev.y)
    const lenOut = Math.hypot(next.x - cur.x, next.y - cur.y)
    if (lenIn < 0.5 || lenOut < 0.5) {
      parts.push(`L ${cur.x},${cur.y}`)
      continue
    }
    const r = Math.min(radius, lenIn / 2, lenOut / 2)
    const inPt = { x: cur.x - ((cur.x - prev.x) / lenIn) * r, y: cur.y - ((cur.y - prev.y) / lenIn) * r }
    const outPt = { x: cur.x + ((next.x - cur.x) / lenOut) * r, y: cur.y + ((next.y - cur.y) / lenOut) * r }
    parts.push(`L ${inPt.x.toFixed(1)},${inPt.y.toFixed(1)}`)
    parts.push(`Q ${cur.x},${cur.y} ${outPt.x.toFixed(1)},${outPt.y.toFixed(1)}`)
  }
  const last = route[route.length - 1]
  parts.push(`L ${last.x},${last.y}`)
  return parts.join(' ')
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
 * Radial/ring layouts use a gentle bezier that leaves the nearest handle along
 * the ray; grid layout draws the explicit gutter route (`data.route`) as a
 * rounded orthogonal polyline. Neither passes through another node card.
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
    const bow = data?.bow ?? 16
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
