import { BaseEdge, type Edge, type EdgeProps, getSmoothStepPath } from '@xyflow/react'

export interface LanternEdgeData extends Record<string, unknown> {
  online: boolean
  highlighted?: boolean
  dimmed?: boolean
  label?: string
  /** 'tailnet' renders a dashed teal link (Tailscale overlay, not LAN). */
  tone?: 'lan' | 'tailnet'
}

export type LanternEdgeType = Edge<LanternEdgeData, 'lantern'>

/**
 * Custom topology edge.
 * - online: solid cyan/blue line with an animated "flow" dash overlay.
 * - offline: dashed slate line, no animation.
 * - highlighted: brighter + thicker when hovering either endpoint.
 */
export function LanternEdge({
  id,
  sourceX,
  sourceY,
  targetX,
  targetY,
  sourcePosition,
  targetPosition,
  data,
}: EdgeProps<LanternEdgeType>) {
  const online = data?.online ?? false
  const highlighted = data?.highlighted ?? false
  const dimmed = data?.dimmed ?? false
  const tailnet = data?.tone === 'tailnet'

  const [edgePath] = getSmoothStepPath({
    sourceX,
    sourceY,
    sourcePosition,
    targetX,
    targetY,
    targetPosition,
    borderRadius: 22,
    offset: 28,
  })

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
          strokeDasharray="4 20"
          className="lantern-edge-flow pointer-events-none"
          style={{ animation: 'flow 1.1s linear infinite' }}
        />
      )}
    </>
  )
}
