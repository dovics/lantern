import type { Position } from '@xyflow/react'
import type { Device } from '../api/types'

/**
 * Approximate rendered node size (used for layout centring / spacing).
 * Cards are height-estimated per node by `cardMetrics.ts` and passed via
 * `heights`; these constants are the conservative fallbacks used when a
 * caller does not supply per-node heights.
 */
export const NODE_W = 224
export const NODE_H = 160

/** Tailnet hub card size (flow coordinates), used to centre the hub in grid cells. */
export const TAILNET_HUB_W = 224
export const TAILNET_HUB_H = 112
/** Fallback height of a rendered tailnet device card (badge + DNS/OS lines). */
export const TAILNET_DEVICE_H = 200
/** Fallback height of a LAN node merged with a linked tailnet device (second IP line). */
export const COMBINED_MERGED_H = 218
/** Fallback height of a LAN node representing a merge group (extra member-IP row). */
export const MERGED_GROUP_H = 216
/** Fallback height of a LAN node with both merged random-MAC members and a linked tailnet record. */
export const COMBINED_MERGED_GROUP_H = 238

/**
 * Extra half-diagonal clearance for cards up to `maxH` tall (224 wide): keeps
 * ring / fan spacing and bezier clearance in step with taller cards.
 */
export function cardClearance(maxH: number, base = 28): number {
  return Math.ceil(Math.hypot(NODE_W / 2, Math.max(NODE_H, maxH) / 2) + base)
}

export type LayoutMode = 'radial' | 'ring' | 'grid'

export const LAYOUT_LABELS: Record<LayoutMode, string> = {
  radial: '放射布局',
  ring: '环形布局',
  grid: '网格布局',
}

export interface Point {
  x: number
  y: number
}

export interface LayoutResult {
  /** node top-left positions keyed by device id */
  positions: Record<number, { x: number; y: number }>
  /** node centre points keyed by device id (used for edge handle picking) */
  centres: Record<number, { x: number; y: number }>
  /**
   * Optional orthogonal edge routes (flow coordinates), keyed by target device
   * id (every topology edge is a star edge from the gateway / tailnet hub).
   * Present for grid layout where edges run through the gutters between cells.
   */
  routes?: Record<number, Point[]>
}

export interface TailnetLayoutResult extends LayoutResult {
  /** hub card centre (flow coordinates) */
  hub: { x: number; y: number }
}

export interface HandlePair {
  sourceHandle: string
  targetHandle: string
}

// String literals typed as Position so this module has no runtime dependency
// on @xyflow/react (keeps it usable from plain node/unit scripts).
const POS_LEFT = 'left' as Position
const POS_RIGHT = 'right' as Position
const POS_TOP = 'top' as Position
const POS_BOTTOM = 'bottom' as Position

function toResult(
  centres: Record<number, { x: number; y: number }>,
  routes?: Record<number, Point[]>,
  nodeH: number = NODE_H,
  heights?: Record<number, number>,
): LayoutResult {
  const positions: Record<number, { x: number; y: number }> = {}
  for (const key of Object.keys(centres)) {
    const id = Number(key)
    const c = centres[id]
    const h = heights?.[id] ?? nodeH
    positions[id] = { x: Math.round(c.x - NODE_W / 2), y: Math.round(c.y - h / 2) }
  }
  return routes ? { positions, centres, routes } : { positions, centres }
}

/**
 * Places `count` satellites around the origin on one or two concentric rings
 * so that every hub→satellite edge can travel radially without crossing
 * another satellite card:
 * - A single ring is used up to 11 satellites (keeps small topologies airy).
 * - Above that, the inner ring holds ceil(n/2) evenly spaced nodes and the
 *   outer ring sits on the angular midpoints between them ("half-slot"
 *   offset). Every ray to an outer node therefore threads the gap between two
 *   inner cards with enough perpendicular room, and every ray to an inner
 *   node only meets its own card. Outer nodes are also at least `ringGap` px
 *   farther out so cards in different rings never overlap.
 */
const RING_CARD_CLEARANCE = 170 // half-diagonal of a 224x172 card + padding + curve bow
const RING_GAP = 228 // radial separation between rings: keeps cards >= 290px apart
function ringPoints(
  count: number,
  spacing: number,
  minRadius: number,
  startAngle = -Math.PI / 2,
  clearance = RING_CARD_CLEARANCE,
): Point[] {
  const out: Point[] = []
  if (count <= 0) return out
  if (count <= 11) {
    const needed = count <= 1 ? 0 : Math.max(spacing, 2 * clearance) / (2 * Math.sin(Math.PI / count))
    const r = Math.max(minRadius, needed)
    for (let i = 0; i < count; i++) {
      const angle = startAngle + (2 * Math.PI * i) / count
      out.push({ x: Math.round(Math.cos(angle) * r), y: Math.round(Math.sin(angle) * r) })
    }
    return out
  }

  const n1 = Math.ceil(count / 2)
  const n2 = count - n1
  const half = Math.PI / n1
  const r1 = Math.max(minRadius, clearance / Math.sin(half), spacing / (2 * Math.sin(half)))
  const r2 = Math.max(r1 + RING_GAP, spacing / (2 * Math.sin(half)))

  for (let i = 0; i < n1; i++) {
    const angle = startAngle + (2 * Math.PI * i) / n1
    out.push({ x: Math.round(Math.cos(angle) * r1), y: Math.round(Math.sin(angle) * r1) })
  }
  // Outer nodes take a spread-out subset of the inner ring's midpoints.
  const seen = new Set<number>()
  for (let j = 0; j < n2; j++) {
    let idx = Math.floor(((j + 0.5) * n1) / n2)
    while (seen.has(idx)) idx = (idx + 1) % n1
    seen.add(idx)
    const angle = startAngle + half + (2 * Math.PI * idx) / n1
    out.push({ x: Math.round(Math.cos(angle) * r2), y: Math.round(Math.sin(angle) * r2) })
  }
  return out
}

/** Cell geometry for the grid layout. */
interface GridSpec {
  cols: number
  rows: number
  gapX: number
  gapY: number
  centre: { col: number; row: number }
  cellOf: Map<number, { col: number; row: number }>
}

function gridCellCentre(col: number, row: number, spec: Pick<GridSpec, 'cols' | 'rows' | 'gapX' | 'gapY'>): Point {
  return {
    x: Math.round((col - (spec.cols - 1) / 2) * spec.gapX),
    y: Math.round((row - (spec.rows - 1) / 2) * spec.gapY),
  }
}

/** Boundary lane between column `k-1` and column `k` (k = 0..cols). */
function laneX(k: number, cols: number, gapX: number): number {
  return (k - cols / 2) * gapX
}
/** Boundary lane between row `k-1` and row `k` (k = 0..rows). */
function laneY(k: number, rows: number, gapY: number): number {
  return (k - rows / 2) * gapY
}

/**
 * Orthogonal route through grid gutters (never through a cell / node card).
 * All segments run on the boundary lanes between cells or on the short stub
 * from a card's side edge to the adjacent lane (gap/2 - NODE_W/2 = 28px clear).
 */
function gridRoute(
  fromId: number,
  toId: number,
  spec: GridSpec,
  hubHalfW = NODE_W / 2,
): Point[] {
  const fromCell = spec.cellOf.get(fromId)
  const toCell = spec.cellOf.get(toId)
  if (!fromCell || !toCell) return []
  const from = gridCellCentre(fromCell.col, fromCell.row, spec)
  const to = gridCellCentre(toCell.col, toCell.row, spec)

  // Leave the source card towards the target's column (ties go right).
  const dir = toCell.col >= fromCell.col ? 1 : -1
  const sourceLaneK = dir > 0 ? fromCell.col + 1 : fromCell.col
  const sx = laneX(sourceLaneK, spec.cols, spec.gapX)
  const srcHandle: Point = { x: from.x + dir * hubHalfW, y: from.y }

  // Pick the target-column boundary lane closest to the source lane.
  const leftLane = laneX(toCell.col, spec.cols, spec.gapX)
  const rightLane = laneX(toCell.col + 1, spec.cols, spec.gapX)
  let tx: number
  let enterDir: number // -1 = enter target from its left side, +1 = from its right
  if (sx <= leftLane) {
    tx = leftLane
    enterDir = -1
  } else if (sx >= rightLane) {
    tx = rightLane
    enterDir = 1
  } else {
    tx = sx
    enterDir = sx === leftLane ? -1 : 1
  }
  const tgtHandle: Point = { x: to.x + enterDir * (NODE_W / 2), y: to.y }

  const pts: Point[] = [srcHandle, { x: sx, y: from.y }]
  if (Math.abs(sx - tx) < 0.5) {
    // Same gutter lane: travel straight down/up the gutter, then stub in.
    pts.push({ x: sx, y: to.y })
  } else {
    // Choose the horizontal lane on the side of the target row.
    let hk: number
    if (toCell.row < fromCell.row) hk = fromCell.row
    else if (toCell.row > fromCell.row) hk = fromCell.row + 1
    else hk = fromCell.row + 1 <= spec.rows ? fromCell.row + 1 : fromCell.row
    hk = Math.max(0, Math.min(spec.rows, hk))
    const hy = laneY(hk, spec.rows, spec.gapY)
    pts.push({ x: sx, y: hy }, { x: tx, y: hy }, { x: tx, y: to.y })
  }
  pts.push(tgtHandle)
  return dedupePoints(pts)
}

function dedupePoints(pts: Point[]): Point[] {
  const out: Point[] = []
  for (const p of pts) {
    const prev = out[out.length - 1]
    if (!prev || Math.abs(prev.x - p.x) > 0.5 || Math.abs(prev.y - p.y) > 0.5) {
      out.push({ x: Math.round(p.x), y: Math.round(p.y) })
    }
  }
  return out
}

/** Builds a grid spec and assigns cells: hub at the centre cell, satellites fill the rest. */
function buildGrid(satellites: Device[], hubId: number | null, maxH: number = NODE_H): GridSpec {
  const total = satellites.length + (hubId != null ? 1 : 0)
  const cols = Math.max(1, Math.ceil(Math.sqrt(Math.max(1, total) * 1.55)))
  const rows = Math.max(1, Math.ceil(total / cols))
  const gapX = NODE_W + 56
  // Extra vertical room: nodes can grow ~1 line taller (classification hint,
  // merged-member line) and the hover quick-action bar floats just below each card.
  const gapY = Math.max(NODE_H + 86, maxH + 64)
  const centreCol = Math.floor((cols - 1) / 2)
  // Bias the centre cell to the middle row so the gateway sits visually centred.
  const centreRow = hubId != null ? Math.floor((rows - 1) / 2) : -1
  const cellOf = new Map<number, { col: number; row: number }>()
  if (hubId != null) cellOf.set(hubId, { col: centreCol, row: centreRow })
  let idx = 0
  for (let row = 0; row < rows; row++) {
    for (let col = 0; col < cols; col++) {
      if (hubId != null && col === centreCol && row === centreRow) continue
      const d = satellites[idx]
      if (!d) break
      cellOf.set(d.id, { col, row })
      idx++
    }
  }
  return { cols, rows, gapX, gapY, centre: { col: centreCol, row: centreRow }, cellOf }
}

/**
 * Computes node positions for the LAN topology (callers pass LAN devices only).
 * - radial: gateway at the centre, devices evenly on one wide ring.
 * - ring: gateway at the centre, devices evenly on one tighter ring.
 * - grid: gateway in the centre cell; other devices fill the remaining cells
 *   and edges are routed orthogonally through the gutters (`routes`).
 */
export function layoutDevices(
  devices: Device[],
  mode: LayoutMode,
  opts: { heights?: Record<number, number> } = {},
): LayoutResult {
  const heights = opts.heights ?? {}
  const maxH = Math.max(NODE_H, ...Object.values(heights))
  const centres: Record<number, { x: number; y: number }> = {}
  if (devices.length === 0) return toResult(centres, undefined, NODE_H, heights)

  const gateway = devices.find((d) => d.is_gateway)
  const satellites = gateway ? devices.filter((d) => d.id !== gateway.id) : devices

  if (mode === 'grid') {
    const spec = buildGrid(satellites, gateway ? gateway.id : null, maxH)
    if (gateway) centres[gateway.id] = gridCellCentre(spec.centre.col, spec.centre.row, spec)
    satellites.forEach((d) => {
      const cell = spec.cellOf.get(d.id)
      if (cell) centres[d.id] = gridCellCentre(cell.col, cell.row, spec)
    })
    const routes: Record<number, Point[]> = {}
    if (gateway) {
      for (const d of satellites) {
        const r = gridRoute(gateway.id, d.id, spec)
        if (r.length >= 2) routes[d.id] = r
      }
    }
    return toResult(centres, routes, NODE_H, heights)
  }

  if (!gateway && satellites.length === 1) {
    centres[satellites[0].id] = { x: 0, y: 0 }
    return toResult(centres, undefined, NODE_H, heights)
  }

  if (gateway) centres[gateway.id] = { x: 0, y: 0 }

  const spacing = mode === 'radial' ? 300 : 290
  const minRadius = mode === 'radial' ? 400 : 340
  const points = ringPoints(satellites.length, spacing, minRadius, -Math.PI / 2, Math.max(RING_CARD_CLEARANCE, cardClearance(maxH)))
  satellites.forEach((d, i) => {
    centres[d.id] = points[i] ?? { x: 0, y: 0 }
  })
  return toResult(centres, undefined, NODE_H, heights)
}

/**
 * Points for a half-circle fan around a hub (combined topology). `direction`
 * -1 fans toward negative y (above the hub: LAN devices around the gateway),
 * +1 fans toward positive y (below the hub: tailnet peers around the hub).
 * Like `ringPoints`, a single arc is used for small counts and two
 * sector-aligned arcs (outer nodes on the angular midpoints between inner
 * nodes) for larger ones, so every hub ray threads the gap between cards.
 */
function fanPoints(
  count: number,
  direction: -1 | 1,
  spacing: number,
  minRadius: number,
  clearance = RING_CARD_CLEARANCE,
): Point[] {
  const out: Point[] = []
  if (count <= 0) return out
  const start = direction < 0 ? Math.PI : 0
  if (count <= 5) {
    const needed = count <= 1 ? 0 : Math.max(spacing, 2 * clearance) / (2 * Math.sin(Math.PI / (2 * count)))
    const r = Math.max(minRadius, needed)
    for (let i = 0; i < count; i++) {
      const angle = start + ((i + 0.5) * Math.PI) / count
      out.push({ x: Math.round(Math.cos(angle) * r), y: Math.round(Math.sin(angle) * r) })
    }
    return out
  }

  const n1 = Math.ceil(count / 2)
  const n2 = count - n1
  const half = Math.PI / (2 * n1)
  const r1 = Math.max(minRadius, clearance / Math.sin(half), spacing / (2 * Math.sin(half)))
  const r2 = Math.max(r1 + RING_GAP, spacing / (2 * Math.sin(half)))
  for (let i = 0; i < n1; i++) {
    const angle = start + ((i + 0.5) * Math.PI) / n1
    out.push({ x: Math.round(Math.cos(angle) * r1), y: Math.round(Math.sin(angle) * r1) })
  }
  for (let j = 0; j < n2; j++) {
    // Midpoint slots between consecutive inner nodes (index 0..n1-1).
    const idx = Math.min(n1 - 1, Math.floor(((j + 0.5) * n1) / n2))
    const angle = start + ((idx + 1) * Math.PI) / n1
    out.push({ x: Math.round(Math.cos(angle) * r2), y: Math.round(Math.sin(angle) * r2) })
  }
  return out
}

/** Pseudo cell id used for the Tailscale hub inside the combined grid layout. */
export const COMBINED_HUB_KEY = -1

export interface CombinedLayoutOptions {
  /**
   * Place the Tailscale hub (and route every tailnet node to it). False when
   * there are no tailnet devices at all → the combined graph is plain LAN.
   */
  includeHub?: boolean
  /** per-device card height (merged cards are taller); defaults to NODE_H */
  heights?: Record<number, number>
  /**
   * LAN device ids of dual-network groups (LAN devices linked to a Tailscale
   * record). They connect to BOTH the gateway and the hub, so they are placed
   * in the middle zone between the two cores.
   */
  linkedGroupIds?: number[]
}

export interface CombinedLayoutResult extends TailnetLayoutResult {
  /** centre of the LAN gateway card (null when the LAN has no gateway) */
  gatewayCentre: Point | null
  /**
   * Grid layout only: hub → dual-network group routes keyed by the group's
   * (LAN primary) device id. `routes[id]` keeps its meaning as the route from
   * the LAN gateway (for LAN groups) or from the hub (for tailnet-only peers).
   */
  hubRoutes?: Record<number, Point[]>
}

/**
 * Combined LAN + Tailscale topology layout.
 *
 * With tailnet devices / linked groups present the graph has two cores
 * arranged vertically: the LAN gateway on top with LAN-only groups fanned
 * above it, and the Tailscale hub below with tailnet-only devices fanned
 * below it. Dual-network groups (LAN devices linked to a Tailscale record,
 * `opts.linkedGroupIds`) sit on the left/right sides of the corridor between
 * the two cores so they link to BOTH the gateway and the hub without any
 * gateway↔hub bridge edge. There is deliberately no gateway↔hub edge.
 * Without any tailnet relation at all it is exactly `layoutDevices`.
 *
 * `lanDevices` must include the gateway; `tailnetDevices` are the tailnet
 * records that are NOT merged into a LAN device (those are represented by
 * their LAN primary record).
 */
export function layoutCombinedDevices(
  lanDevices: Device[],
  tailnetDevices: Device[],
  mode: LayoutMode,
  opts: CombinedLayoutOptions = {},
): CombinedLayoutResult {
  const includeHub = opts.includeHub ?? true
  const heights = opts.heights ?? {}
  const linkedSet = new Set(opts.linkedGroupIds ?? [])
  if (includeHub && tailnetDevices.length === 0 && linkedSet.size === 0) {
    // LAN-only combined view (Tailscale unavailable): still use the plain LAN
    // layout, honouring taller merge-group cards and padding the card height.
    const base = layoutDevices(lanDevices, mode, { heights })
    return { ...base, hub: { x: 0, y: 0 }, gatewayCentre: null }
  }
  if (!includeHub) {
    const base = layoutDevices(lanDevices, mode, { heights })
    return { ...base, hub: { x: 0, y: 0 }, gatewayCentre: null }
  }

  const gateway = lanDevices.find((d) => d.is_gateway) ?? null
  const lanSatellites = gateway ? lanDevices.filter((d) => d.id !== gateway.id) : lanDevices
  const centres: Record<number, { x: number; y: number }> = {}

  const makePositions = (): Record<number, { x: number; y: number }> => {
    const positions: Record<number, { x: number; y: number }> = {}
    for (const d of [...lanDevices, ...tailnetDevices]) {
      const c = centres[d.id]
      if (!c) continue
      const h = heights[d.id] ?? (tailnetDevices.some((t) => t.id === d.id) ? TAILNET_DEVICE_H : NODE_H)
      positions[d.id] = { x: Math.round(c.x - NODE_W / 2), y: Math.round(c.y - h / 2) }
    }
    return positions
  }

  if (mode === 'grid') {
    const linkedLan = lanSatellites.filter((d) => linkedSet.has(d.id))
    const lanOnly = lanSatellites.filter((d) => !linkedSet.has(d.id))
    const hasLinked = linkedLan.length > 0
    const total = lanDevices.length + tailnetDevices.length + 1
    const cols = Math.max(1, Math.ceil(Math.sqrt(Math.max(1, total) * 1.55)))
    const baseRows = Math.max(1, Math.ceil(total / cols))
    // A middle band row is needed between gateway and hub for dual-network
    // groups when the topology is small (otherwise the regular grid applies).
    const rows = hasLinked && gateway && baseRows < 3 ? 3 : baseRows
    const gapX = NODE_W + 56
    const maxH = Math.max(NODE_H, ...Object.values(heights))
    // Vertical pitch: fit the tallest card plus room for the hover action bar
    // below it (the bar floats out-of-node and must not hide the next row).
    const gapY = Math.max(NODE_H + 86, maxH + 86)
    const centreRow = Math.floor((rows - 1) / 2)
    const gwCol = Math.floor((cols - 1) / 2)
    let gatewayCell: { col: number; row: number } | null = null
    let hubCell: { col: number; row: number }
    if (gateway) {
      if (hasLinked) {
        // Gateway above, hub below, one row in between for dual-network groups.
        const gwRow = Math.max(0, centreRow - 1)
        gatewayCell = { col: gwCol, row: gwRow }
        hubCell = { col: gwCol, row: Math.min(rows - 1, gwRow + 2) }
      } else {
        // No dual-network groups: hub sits next to the gateway (legacy layout).
        gatewayCell = { col: gwCol, row: centreRow }
        hubCell = { col: Math.min(cols - 1, gwCol + 1), row: centreRow }
      }
    } else {
      hubCell = { col: gwCol, row: centreRow }
    }

    const cellKey = (c: { col: number; row: number }) => `${c.col},${c.row}`
    const used = new Set<string>([cellKey(hubCell)])
    if (gatewayCell) used.add(cellKey(gatewayCell))
    const free: { col: number; row: number }[] = []
    for (let row = 0; row < rows; row++) {
      for (let col = 0; col < cols; col++) {
        if (!used.has(`${col},${row}`)) free.push({ col, row })
      }
    }
    const dist2 = (a: { col: number; row: number }, b: { col: number; row: number }) =>
      (a.col - b.col) * (a.col - b.col) + (a.row - b.row) * (a.row - b.row)
    const centreCol = Math.floor((cols - 1) / 2)

    const cellOf = new Map<number, { col: number; row: number }>()
    if (gatewayCell) cellOf.set(gateway?.id as number, gatewayCell)
    cellOf.set(COMBINED_HUB_KEY, hubCell)

    if (hasLinked) {
      // Assign cells nearest the corridor midpoint first so dual-network
      // groups sit between the gateway and the hub / on their sides, then
      // LAN-only groups near the gateway and tailnet-only peers near the hub.
      const pick = (pool: { col: number; row: number }[], score: (c: { col: number; row: number }) => number) => {
        if (pool.length === 0) return undefined
        let bi = 0
        let bs = score(pool[0])
        for (let i = 1; i < pool.length; i++) {
          const s = score(pool[i])
          if (
            s < bs - 1e-9 ||
            (Math.abs(s - bs) <= 1e-9 &&
              (pool[i].row < pool[bi].row || (pool[i].row === pool[bi].row && pool[i].col < pool[bi].col)))
          ) {
            bi = i
            bs = s
          }
        }
        return pool.splice(bi, 1)[0]
      }
      const rem = free.slice()
      const lowRow = gatewayCell ? Math.min(gatewayCell.row, hubCell.row) : -1
      const highRow = gatewayCell ? Math.max(gatewayCell.row, hubCell.row) : -1
      const scoreLinked = (c: { col: number; row: number }) => {
        if (!gatewayCell) return dist2(c, hubCell)
        const between = c.row > lowRow && c.row < highRow
        return (between ? -1e6 : 0) + dist2(c, gatewayCell) + dist2(c, hubCell)
      }
      const scoreGw = gatewayCell
        ? (c: { col: number; row: number }) => dist2(c, gatewayCell as { col: number; row: number })
        : (c: { col: number; row: number }) => c.row * 1000 + Math.abs(c.col - centreCol)
      for (const d of linkedLan) {
        const cell = pick(rem, scoreLinked)
        if (cell) cellOf.set(d.id, cell)
      }
      for (const d of lanOnly) {
        const cell = pick(rem, scoreGw)
        if (cell) cellOf.set(d.id, cell)
      }
      for (const d of tailnetDevices) {
        const cell = pick(rem, (c) => dist2(c, hubCell))
        if (cell) cellOf.set(d.id, cell)
      }
    } else {
      let gwCells: { col: number; row: number }[]
      const hubCells: { col: number; row: number }[] = []
      if (gatewayCell) {
        gwCells = free.filter((c) => dist2(c, gatewayCell) <= dist2(c, hubCell))
        for (const c of free) if (dist2(c, gatewayCell) > dist2(c, hubCell)) hubCells.push(c)
      } else {
        gwCells = []
        hubCells.push(...free)
      }
      const dcGw = (c: { col: number; row: number }) =>
        gatewayCell ? dist2(c, gatewayCell) : c.row * 1000 + Math.abs(c.col - centreCol)
      const dcHub = (c: { col: number; row: number }) => dist2(c, hubCell)
      gwCells.sort((a, b) => dcGw(a) - dcGw(b) || a.row - b.row || a.col - b.col)
      hubCells.sort((a, b) => dcHub(a) - dcHub(b) || a.row - b.row || a.col - b.col)
      // LAN satellites take cells nearest the gateway; overflow borrows the
      // hub region's cells nearest the gateway so LAN cards stay clustered.
      const gwPool = gwCells.slice()
      const hubPool = hubCells.slice()
      for (const d of lanOnly) {
        let cell = gwPool.shift()
        if (!cell && hubPool.length > 0) {
          hubPool.sort((a, b) => dcGw(a) - dcGw(b) || a.row - b.row || a.col - b.col)
          cell = hubPool.shift()
        }
        if (cell) cellOf.set(d.id, cell)
      }
      // Tailnet-only nodes take the hub-side cells; if those ran out (dense LAN
      // neighbourhood), borrow whatever cells remain on the LAN side.
      const tailPool = [...hubPool, ...gwPool].sort(
        (a, b) => dcHub(a) - dcHub(b) || a.row - b.row || a.col - b.col,
      )
      for (const d of tailnetDevices) {
        const cell = tailPool.shift()
        if (cell) cellOf.set(d.id, cell)
      }
    }

    const spec: GridSpec = { cols, rows, gapX, gapY, centre: hubCell, cellOf }
    const hubC = gridCellCentre(hubCell.col, hubCell.row, spec)
    const gatewayCentre = gatewayCell ? gridCellCentre(gatewayCell.col, gatewayCell.row, spec) : null
    if (gateway && gatewayCentre) centres[gateway.id] = gatewayCentre
    for (const d of [...lanSatellites, ...tailnetDevices]) {
      const cell = cellOf.get(d.id)
      if (cell) centres[d.id] = gridCellCentre(cell.col, cell.row, spec)
    }
    const routes: Record<number, Point[]> = {}
    const hubRoutes: Record<number, Point[]> = {}
    if (gateway && gatewayCentre) {
      for (const d of lanSatellites) {
        const r = gridRoute(gateway.id, d.id, spec)
        if (r.length >= 2) routes[d.id] = r
      }
    }
    for (const d of tailnetDevices) {
      const r = gridRoute(COMBINED_HUB_KEY, d.id, spec, TAILNET_HUB_W / 2)
      if (r.length >= 2) routes[d.id] = r
    }
    // Hub → dual-network groups (second star edge; no hub↔gateway bridge).
    for (const d of linkedLan) {
      const r = gridRoute(COMBINED_HUB_KEY, d.id, spec, TAILNET_HUB_W / 2)
      if (r.length >= 2) hubRoutes[d.id] = r
    }
    return {
      positions: makePositions(),
      centres,
      routes,
      hub: hubC,
      gatewayCentre,
      ...(hasLinked ? { hubRoutes } : {}),
    }
  }

  // Radial / ring: gateway top centre, hub bottom centre. LAN-only groups fan
  // above the gateway and tailnet-only peers fan below the hub. Dual-network
  // groups sit on left/right wing arcs around the corridor midpoint so each
  // one has a clear ray to both the gateway (above) and the hub (below).
  const spacing = mode === 'radial' ? 300 : 290
  const minRadius = mode === 'radial' ? 400 : 340
  const gap = mode === 'radial' ? 360 : 330
  const linkedLan = lanSatellites.filter((d) => linkedSet.has(d.id))
  const useWings = linkedLan.length > 0 && gateway != null
  const fanLan = useWings ? lanSatellites.filter((d) => !linkedSet.has(d.id)) : lanSatellites

  const wingPos = new Map<number, Point>()
  let wingHalfSpan = 0
  let wingMaxH = NODE_H
  if (useWings) {
    const spread = Math.PI / 3
    const wingSep = 340
    const left = linkedLan.filter((_, i) => i % 2 === 0)
    const right = linkedLan.filter((_, i) => i % 2 === 1)
    const placeWing = (nodes: Device[], side: -1 | 1) => {
      const m = nodes.length
      if (m === 0) return
      const step = m > 1 ? (2 * spread) / (m - 1) : 0
      const maxNodeH = Math.max(NODE_H, ...nodes.map((d) => heights[d.id] ?? NODE_H))
      wingMaxH = Math.max(wingMaxH, maxNodeH)
      const sep = Math.max(wingSep, maxNodeH + 120)
      const radius = m > 1 ? Math.max(380, sep / (2 * Math.sin(step / 2))) : 380
      const base = side < 0 ? Math.PI : 0
      nodes.forEach((d, i) => {
        const angle = m > 1 ? base - spread + i * step : base
        const p = { x: Math.round(Math.cos(angle) * radius), y: Math.round(Math.sin(angle) * radius) }
        wingPos.set(d.id, p)
        wingHalfSpan = Math.max(wingHalfSpan, Math.abs(p.y))
      })
    }
    placeWing(left, -1)
    placeWing(right, 1)
  }

  // Keep the gateway / hub cards clear of the wing cards (half card height +
  // margin) so the vertical span is large enough for the dual-network groups.
  const wingPad = useWings ? wingHalfSpan + Math.round(wingMaxH / 2) + 160 : Math.round(gap / 2)
  const halfGap = Math.max(Math.round(gap / 2), wingPad)
  const gatewayCentre = gateway ? { x: 0, y: -halfGap } : null
  const hub = gateway ? { x: 0, y: halfGap } : { x: 0, y: 0 }
  if (gateway && gatewayCentre) centres[gateway.id] = gatewayCentre
  for (const [id, p] of wingPos) centres[id] = p

  const lanBase = gatewayCentre ?? { x: 0, y: -halfGap }
  const lanFanMaxH = Math.max(NODE_H, ...fanLan.map((d) => heights[d.id] ?? NODE_H), gateway ? heights[gateway.id] ?? NODE_H : NODE_H)
  const lanPoints = fanPoints(fanLan.length, -1, spacing, minRadius, Math.max(210, cardClearance(lanFanMaxH)))
  fanLan.forEach((d, i) => {
    const p = lanPoints[i] ?? { x: 0, y: 0 }
    centres[d.id] = { x: lanBase.x + p.x, y: lanBase.y + p.y }
  })
  const tailFanMaxH = Math.max(TAILNET_DEVICE_H, ...tailnetDevices.map((d) => heights[d.id] ?? TAILNET_DEVICE_H))
  const tailPoints = fanPoints(tailnetDevices.length, 1, spacing, minRadius, Math.max(215, cardClearance(tailFanMaxH)))
  tailnetDevices.forEach((d, i) => {
    const p = tailPoints[i] ?? { x: 0, y: 0 }
    centres[d.id] = { x: hub.x + p.x, y: hub.y + p.y }
  })

  return { positions: makePositions(), centres, hub, gatewayCentre }
}

/**
 * Tailscale topology layout: a central hub card (tailnet / MagicDNS / this
 * host's self IP) with peer nodes around it (radial / ring) or after it in a
 * grid centred on the hub. Callers pass tailnet devices only.
 */
export function layoutTailnetDevices(
  devices: Device[],
  mode: LayoutMode,
  opts: { heights?: Record<number, number> } = {},
): TailnetLayoutResult {
  const heights = opts.heights ?? {}
  const maxH = Math.max(TAILNET_DEVICE_H, ...Object.values(heights))
  const centres: Record<number, { x: number; y: number }> = {}
  const hub = { x: 0, y: 0 }
  if (devices.length === 0) return { ...toResult(centres, undefined, TAILNET_DEVICE_H, heights), hub }

  if (mode === 'grid') {
    const hubKey = -1
    const spec = buildGrid(devices, hubKey, maxH)
    const hc = gridCellCentre(spec.centre.col, spec.centre.row, spec)
    Object.assign(hub, hc)
    devices.forEach((d) => {
      const cell = spec.cellOf.get(d.id)
      if (cell) centres[d.id] = gridCellCentre(cell.col, cell.row, spec)
    })
    const routes: Record<number, Point[]> = {}
    for (const d of devices) {
      const r = gridRoute(hubKey, d.id, spec, TAILNET_HUB_W / 2)
      if (r.length >= 2) routes[d.id] = r
    }
    return { ...toResult(centres, routes, TAILNET_DEVICE_H, heights), hub }
  }

  const spacing = mode === 'radial' ? 300 : 290
  const minRadius = mode === 'radial' ? 400 : 340
  // Tailnet device cards are taller (badge / DNS / OS lines), so keep extra
  // room so the bezier from the hub never grazes a neighbouring card's corner.
  const points = ringPoints(devices.length, spacing, minRadius, -Math.PI / 2, Math.max(205, cardClearance(maxH)))
  devices.forEach((d, i) => {
    centres[d.id] = points[i] ?? { x: 0, y: 0 }
  })
  return { ...toResult(centres, undefined, TAILNET_DEVICE_H, heights), hub }
}

/**
 * Picks the nearest side handle on each node for an edge between two centres.
 * Nodes expose hidden handles with ids "top" | "right" | "bottom" | "left".
 * Uses the aspect ratio of the card so the edge leaves along the ray direction
 * (not just the dominant axis), which keeps curves inside the angular sector.
 */
/** Side of a card (of size w×h) that a ray in direction (dx, dy) exits through. */
function exitSide(dx: number, dy: number, size: { w: number; h: number }): 'left' | 'right' | 'top' | 'bottom' {
  if (Math.abs(dx) / size.w >= Math.abs(dy) / size.h) return dx >= 0 ? 'right' : 'left'
  return dy >= 0 ? 'bottom' : 'top'
}

/** Handle ids for a given exit side: source id, target id, and React Flow positions. */
function sideHandles(side: 'left' | 'right' | 'top' | 'bottom'): HandlePair & {
  sourcePosition: Position
  targetPosition: Position
} {
  switch (side) {
    case 'right':
      return { sourceHandle: 'right', targetHandle: 'left-target', sourcePosition: POS_RIGHT, targetPosition: POS_LEFT }
    case 'left':
      return { sourceHandle: 'left', targetHandle: 'right-target', sourcePosition: POS_LEFT, targetPosition: POS_RIGHT }
    case 'bottom':
      return { sourceHandle: 'bottom', targetHandle: 'top-target', sourcePosition: POS_BOTTOM, targetPosition: POS_TOP }
    default:
      return { sourceHandle: 'top', targetHandle: 'bottom-target', sourcePosition: POS_TOP, targetPosition: POS_BOTTOM }
  }
}

export function pickHandles(
  from: Point,
  to: Point,
  fromSize: { w: number; h: number } = { w: NODE_W, h: NODE_H },
  toSize: { w: number; h: number } = { w: NODE_W, h: NODE_H },
): HandlePair & { sourcePosition: Position; targetPosition: Position } {
  const dx = to.x - from.x
  const dy = to.y - from.y
  // For a star edge both ends pick the corresponding side; when the two cards
  // disagree (e.g. elongated hub) the source side wins so the handles stay paired.
  void toSize
  return sideHandles(exitSide(dx, dy, fromSize))
}

function sideToPosition(side: 'left' | 'right' | 'top' | 'bottom'): Position {
  switch (side) {
    case 'left':
      return POS_LEFT
    case 'right':
      return POS_RIGHT
    case 'bottom':
      return POS_BOTTOM
    default:
      return POS_TOP
  }
}

/** Derives source/target handles from an explicit orthogonal route polyline. */
export function pickRouteHandles(
  points: Point[],
): (HandlePair & { sourcePosition: Position; targetPosition: Position }) | null {
  const pts = dedupePoints(points)
  if (pts.length < 2) return null
  const srcSide = exitSide(pts[1].x - pts[0].x, pts[1].y - pts[0].y, { w: 1, h: 1 })
  const prev = pts[pts.length - 2]
  const last = pts[pts.length - 1]
  // Side of the target card that faces the previous point (where the edge enters).
  const entryFace = exitSide(prev.x - last.x, prev.y - last.y, { w: 1, h: 1 })
  return {
    sourceHandle: srcSide,
    targetHandle: `${entryFace}-target`,
    sourcePosition: sideToPosition(srcSide),
    targetPosition: sideToPosition(entryFace),
  }
}

/** Builds an SVG path for a polyline with rounded corners. */
export function roundedPolylinePath(points: Point[], radius = 16): string {
  const pts = dedupePoints(points)
  if (pts.length === 0) return ''
  if (pts.length === 1) return `M ${pts[0].x},${pts[0].y}`
  const parts: string[] = [`M ${pts[0].x},${pts[0].y}`]
  for (let i = 1; i < pts.length - 1; i++) {
    const prev = pts[i - 1]
    const cur = pts[i]
    const next = pts[i + 1]
    const lenIn = Math.hypot(cur.x - prev.x, cur.y - prev.y)
    const lenOut = Math.hypot(next.x - cur.x, next.y - cur.y)
    const r = Math.min(radius, lenIn / 2, lenOut / 2)
    if (r < 0.5) {
      parts.push(`L ${cur.x},${cur.y}`)
      continue
    }
    const inPt = {
      x: cur.x - ((cur.x - prev.x) / lenIn) * r,
      y: cur.y - ((cur.y - prev.y) / lenIn) * r,
    }
    const outPt = {
      x: cur.x + ((next.x - cur.x) / lenOut) * r,
      y: cur.y + ((next.y - cur.y) / lenOut) * r,
    }
    parts.push(`L ${inPt.x.toFixed(1)},${inPt.y.toFixed(1)}`)
    parts.push(`Q ${cur.x},${cur.y} ${outPt.x.toFixed(1)},${outPt.y.toFixed(1)}`)
  }
  const last = pts[pts.length - 1]
  parts.push(`L ${last.x},${last.y}`)
  return parts.join(' ')
}

// ---------------------------------------------------------------------------
// Overlap self-check (pure, usable from unit tests / debug scripts)
// ---------------------------------------------------------------------------

export interface OverlapEdge {
  source: number | string
  target: number | string
}
export interface OverlapOptions {
  nodeW?: number
  nodeH?: number
  /**
   * optional per-node card heights keyed by device id (merged / tailnet cards
   * are taller than NODE_H). Falls back to `nodeH` per node.
   */
  heights?: Record<number, number>
  /** extra clearance around each card (px) */
  padding?: number
  /** points per curve segment when `paths` is used */
  samples?: number
  /** optional explicit edge polylines keyed by `${source}->${target}` (flow coords) */
  paths?: Record<string, Point[]>
  /** optional radial curves (sampled exactly as rendered) keyed by `${source}->${target}` */
  curves?: Record<string, RadialCurve>
  /** optional smooth grid routes (Catmull-Rom, sampled as rendered) keyed by `${source}->${target}` */
  routes?: Record<string, Point[]>
}

function segmentsIntersectRect(a: Point, b: Point, rect: { x: number; y: number; w: number; h: number }): boolean {
  // Liang–Barsky clipping.
  const dx = b.x - a.x
  const dy = b.y - a.y
  let t0 = 0
  let t1 = 1
  const p = [-dx, dx, -dy, dy]
  const q = [a.x - rect.x, rect.x + rect.w - a.x, a.y - rect.y, rect.y + rect.h - a.y]
  for (let i = 0; i < 4; i++) {
    if (p[i] === 0) {
      if (q[i] < 0) return false
    } else {
      const t = q[i] / p[i]
      if (p[i] < 0) {
        if (t > t1) return false
        if (t > t0) t0 = t
      } else {
        if (t < t0) return false
        if (t < t1) t1 = t
      }
    }
  }
  return t0 <= t1
}

/**
 * Counts how many edges' centre lines pass through a non-endpoint node card.
 * `positions` are node top-left positions (flow coords), `edges` are star edges.
 * Uses explicit polylines from `opts.paths` when provided, otherwise the
 * straight centre-to-centre segment. Pure function: no DOM / React dependency.
 */
export function countEdgeNodeOverlaps(
  positions: Record<number, { x: number; y: number }>,
  edges: OverlapEdge[],
  opts: OverlapOptions = {},
): number {
  const w = opts.nodeW ?? NODE_W
  const h = opts.nodeH ?? NODE_H
  const pad = opts.padding ?? 2
  const samples = opts.samples ?? 32
  const rects = new Map<string, { x: number; y: number; w: number; h: number }>()
  for (const key of Object.keys(positions)) {
    const p = positions[Number(key)]
    if (!p) continue
    const nh = opts.heights?.[Number(key)] ?? h
    rects.set(key, { x: p.x - pad, y: p.y - pad, w: w + 2 * pad, h: nh + 2 * pad })
  }
  let count = 0
  for (const edge of edges) {
    const s = positions[Number(edge.source)]
    const t = positions[Number(edge.target)]
    if (!s || !t) continue
    const key = `${edge.source}->${edge.target}`
    const poly = opts.paths?.[key]
    const curve = opts.curves?.[key]
    const route = opts.routes?.[key]
    let pts: Point[]
    if (poly && poly.length >= 2) {
      pts = []
      for (let i = 0; i < poly.length - 1; i++) {
        for (let k = 0; k < samples; k++) {
          const f = k / samples
          pts.push({ x: poly[i].x + (poly[i + 1].x - poly[i].x) * f, y: poly[i].y + (poly[i + 1].y - poly[i].y) * f })
        }
      }
      pts.push(poly[poly.length - 1])
    } else if (curve) {
      pts = sampleRadialCurve(curve, Math.max(samples, 64))
    } else if (route && route.length >= 2) {
      pts = sampleRoute(route, samples)
    } else {
      pts = [
        { x: s.x + w / 2, y: s.y + h / 2 },
        { x: t.x + w / 2, y: t.y + h / 2 },
      ]
    }
    let hit = false
    for (const [id, rect] of rects) {
      if (id === String(edge.source) || id === String(edge.target)) continue
      for (let i = 0; i < pts.length - 1 && !hit; i++) {
        if (segmentsIntersectRect(pts[i], pts[i + 1], rect)) hit = true
      }
      if (hit) break
    }
    if (hit) count++
  }
  return count
}

// ---------------------------------------------------------------------------
// Radial bezier geometry (star edges from the hub to each satellite)
// ---------------------------------------------------------------------------

export interface RadialCurve {
  source: Point
  target: Point
  c1: Point
  c2: Point
  /** perpendicular bow applied to both control points (px) */
  bow: number
}

/** Point where the ray from `center` towards `toward` crosses the card edge. */
export function cardBoundaryPoint(
  center: Point,
  toward: Point,
  size: { w: number; h: number } = { w: NODE_W, h: NODE_H },
): Point {
  const dx = toward.x - center.x
  const dy = toward.y - center.y
  if (Math.abs(dx) < 1e-6 && Math.abs(dy) < 1e-6) return { ...center }
  const tx = Math.abs(dx) < 1e-6 ? Infinity : size.w / 2 / Math.abs(dx)
  const ty = Math.abs(dy) < 1e-6 ? Infinity : size.h / 2 / Math.abs(dy)
  const t = Math.min(tx, ty)
  return { x: center.x + dx * t, y: center.y + dy * t }
}

/**
 * Geometry for a hub→device star edge: a cubic bezier that leaves both card
 * edges along the centre-to-centre ray (so it stays inside the angular sector
 * and passes through the ring gap) with a natural perpendicular arc. The bow
 * grows with the chord between the two card-edge anchors (capped at 64px) and
 * is also capped by the clearance to the nearest other card; candidates that
 * would still pass through a non-endpoint card are rejected and the curve
 * bows the other way (or farther out) instead.
 * `others` are centres of the non-endpoint nodes (defaults to none).
 */
export function radialCurve(
  from: Point,
  to: Point,
  opts: {
    fromSize?: { w: number; h: number }
    toSize?: { w: number; h: number }
    others?: Point[]
    otherSize?: { w: number; h: number }
  } = {},
): RadialCurve {
  const fromSize = opts.fromSize ?? { w: NODE_W, h: NODE_H }
  const toSize = opts.toSize ?? { w: NODE_W, h: NODE_H }
  const otherSize = opts.otherSize ?? { w: NODE_W, h: NODE_H }
  const dx = to.x - from.x
  const dy = to.y - from.y
  const dist = Math.hypot(dx, dy)
  if (dist < 1e-6) return { source: from, target: to, c1: from, c2: to, bow: 0 }
  const ux = dx / dist
  const uy = dy / dist
  // Unit normal to the centre ray.
  const nx = -uy
  const ny = ux
  const source = cardBoundaryPoint(from, to, fromSize)
  const target = cardBoundaryPoint(to, from, toSize)
  const chord = Math.hypot(target.x - source.x, target.y - source.y)
  if (chord < 1e-6) return { source, target, c1: source, c2: target, bow: 0 }
  // Clearance on both sides of the ray so the arc can bend toward the open
  // side when a neighbour sits directly on the straight line (e.g. custom
  // boards with auto-placed cards).
  let clearPos = Infinity
  let clearNeg = Infinity
  for (const o of opts.others ?? []) {
    const ox = o.x - from.x
    const oy = o.y - from.y
    // Only nodes beside the segment matter (between hub and target, roughly).
    const along = ox * ux + oy * uy
    if (along < 0 || along > dist) continue
    const signed = ox * nx + oy * ny
    const extent = (otherSize.w / 2) * Math.abs(nx) + (otherSize.h / 2) * Math.abs(ny)
    if (signed >= 0) clearPos = Math.min(clearPos, signed - extent)
    if (signed <= 0) clearNeg = Math.min(clearNeg, -signed - extent)
  }
  const pad = 6
  // Arc strength scales with the visible chord, not the centre distance, so
  // large cards never make the control points loop back past the target.
  const desired = Math.min(chord * 0.24, 64)
  const pull = Math.min(chord * 0.42, 240)
  const build = (b: number): RadialCurve => ({
    source,
    target,
    c1: { x: source.x + ux * pull + nx * b, y: source.y + uy * pull + ny * b },
    c2: { x: target.x - ux * pull + nx * b, y: target.y - uy * pull + ny * b },
    bow: b,
  })
  const others = opts.others ?? []
  // Clearance-based natural bow for a given side: the curve sags about 0.75·bow
  // at its midpoint, so cap the bow by the room between the ray and the card.
  const capFor = (clearance: number) =>
    Number.isFinite(clearance) ? Math.max(0, Math.min(desired, (clearance - pad) * 0.7)) : desired
  const bowPos = capFor(clearPos)
  const bowNeg = capFor(clearNeg)
  // Prefer the positive normal on ties for consistent arcs around the ring.
  const preferred = bowPos >= bowNeg ? build(bowPos) : build(-bowNeg)
  if (!curveHitsCards(preferred, others, otherSize, pad)) return preferred
  // A neighbour straddles the ray: try the other side, then increasing
  // magnitudes, picking the smallest arc that clears every card.
  const otherSign = preferred.bow >= 0 ? -1 : 1
  const alternatives: number[] = [otherSign * (preferred.bow >= 0 ? bowNeg : bowPos)]
  const bases = [Math.max(desired, 40), 80, 120, 160, 200, 240]
  for (const mag of bases) alternatives.push(otherSign * mag, -otherSign * mag)
  for (const b of alternatives) {
    const cand = build(b)
    if (!curveHitsCards(cand, others, otherSize, pad)) return cand
  }
  return preferred
}

/** True when a sampled bezier passes through any of the `others` cards. */
function curveHitsCards(
  curve: RadialCurve,
  others: Point[],
  size: { w: number; h: number },
  pad: number,
): boolean {
  if (others.length === 0) return false
  const pts = sampleRadialCurve(curve, 24)
  for (const o of others) {
    const rect = { x: o.x - size.w / 2 - pad, y: o.y - size.h / 2 - pad, w: size.w + 2 * pad, h: size.h + 2 * pad }
    for (let i = 0; i < pts.length - 1; i++) {
      if (segmentsIntersectRect(pts[i], pts[i + 1], rect)) return true
    }
  }
  return false
}

// ---------------------------------------------------------------------------
// Grid route smoothing (Catmull-Rom → cubic bezier segments)
// ---------------------------------------------------------------------------

export interface CubicSegment {
  source: Point
  c1: Point
  c2: Point
  target: Point
}

/** Corner radius (px) for grid route rounding; clamped by adjacent lane stubs. */
export const GRID_ROUTE_RADIUS = 64
/** Cubic circle-approximation constant (0.5523 ≈ 4/3·(√2−1)). */
const ARC_K = 0.5523

/**
 * Converts an orthogonal grid route (through the gutter lanes) into smooth
 * cubic bezier segments: every bend is replaced by a quarter-arc bezier of
 * radius `radius` (clamped to half of each adjacent segment), and every
 * straight run is emitted as a collinear cubic so the whole path is C¹
 * continuous (no sharp corners) while staying inside the gutter lanes.
 */
export function routeBeziers(route: Point[], radius = GRID_ROUTE_RADIUS): CubicSegment[] {
  const pts = dedupePoints(route)
  if (pts.length < 2) return []
  const n = pts.length
  const segLen: number[] = []
  for (let i = 0; i < n - 1; i++) segLen.push(Math.hypot(pts[i + 1].x - pts[i].x, pts[i + 1].y - pts[i].y))
  // Per-corner radius: use the full adjacent stub (so bends start right at the
  // handle when the stub is short), then shrink neighbouring corners so two
  // arcs on the same straight segment never overlap.
  const r: number[] = new Array(n).fill(0)
  for (let i = 1; i < n - 1; i++) {
    if (segLen[i - 1] < 0.5 || segLen[i] < 0.5) continue
    r[i] = Math.min(radius, segLen[i - 1], segLen[i])
  }
  for (let i = 0; i < n - 1; i++) {
    const sum = r[i] + r[i + 1]
    if (sum > segLen[i] && sum > 0.5) {
      const s = segLen[i] / sum
      r[i] *= s
      r[i + 1] *= s
    }
  }
  const segs: CubicSegment[] = []
  const line = (a: Point, b: Point) => {
    segs.push({
      source: a,
      c1: { x: a.x + (b.x - a.x) / 3, y: a.y + (b.y - a.y) / 3 },
      c2: { x: a.x + ((b.x - a.x) * 2) / 3, y: a.y + ((b.y - a.y) * 2) / 3 },
      target: b,
    })
  }
  let cur: Point = pts[0]
  for (let i = 1; i < n - 1; i++) {
    if (r[i] < 0.5 || segLen[i - 1] < 0.5 || segLen[i] < 0.5) continue
    const prev = pts[i - 1]
    const p = pts[i]
    const next = pts[i + 1]
    const din = { x: (p.x - prev.x) / segLen[i - 1], y: (p.y - prev.y) / segLen[i - 1] }
    const dout = { x: (next.x - p.x) / segLen[i], y: (next.y - p.y) / segLen[i] }
    const rr = r[i]
    const a = { x: p.x - din.x * rr, y: p.y - din.y * rr }
    const b = { x: p.x + dout.x * rr, y: p.y + dout.y * rr }
    if (Math.hypot(a.x - cur.x, a.y - cur.y) > 0.5) line(cur, a)
    segs.push({
      source: a,
      c1: { x: a.x + din.x * rr * ARC_K, y: a.y + din.y * rr * ARC_K },
      c2: { x: b.x - dout.x * rr * ARC_K, y: b.y - dout.y * rr * ARC_K },
      target: b,
    })
    cur = b
  }
  const last = pts[n - 1]
  if (Math.hypot(last.x - cur.x, last.y - cur.y) > 0.5) line(cur, last)
  return segs
}

/** SVG path for a smooth (rounded-corner bezier) grid route. */
export function smoothRoutePath(route: Point[], radius = GRID_ROUTE_RADIUS): string {
  const segs = routeBeziers(route, radius)
  if (segs.length === 0) return ''
  const f = (n: number) => n.toFixed(1)
  let d = `M ${f(segs[0].source.x)},${f(segs[0].source.y)}`
  for (const s of segs) {
    d += ` C ${f(s.c1.x)},${f(s.c1.y)} ${f(s.c2.x)},${f(s.c2.y)} ${f(s.target.x)},${f(s.target.y)}`
  }
  return d
}

/** Samples a smooth grid route as a polyline (used by overlap self-checks). */
export function sampleRoute(route: Point[], samplesPerSegment = 24, radius = GRID_ROUTE_RADIUS): Point[] {
  const segs = routeBeziers(route, radius)
  if (segs.length === 0) return route.slice()
  const out: Point[] = [{ ...segs[0].source }]
  for (const s of segs) {
    for (let i = 1; i <= samplesPerSegment; i++) {
      const t = i / samplesPerSegment
      const u = 1 - t
      out.push({
        x: u * u * u * s.source.x + 3 * u * u * t * s.c1.x + 3 * u * t * t * s.c2.x + t * t * t * s.target.x,
        y: u * u * u * s.source.y + 3 * u * u * t * s.c1.y + 3 * u * t * t * s.c2.y + t * t * t * s.target.y,
      })
    }
  }
  return out
}

/** SVG cubic path for a RadialCurve. */
export function radialCurvePath(curve: RadialCurve): string {
  const f = (n: number) => n.toFixed(1)
  return `M ${f(curve.source.x)},${f(curve.source.y)} C ${f(curve.c1.x)},${f(curve.c1.y)} ${f(curve.c2.x)},${f(curve.c2.y)} ${f(curve.target.x)},${f(curve.target.y)}`
}

/** Samples a RadialCurve as a polyline (used by overlap self-checks). */
export function sampleRadialCurve(curve: RadialCurve, samples = 32): Point[] {
  const out: Point[] = []
  const { source: p0, c1, c2, target: p3 } = curve
  for (let i = 0; i <= samples; i++) {
    const t = i / samples
    const u = 1 - t
    out.push({
      x: u * u * u * p0.x + 3 * u * u * t * c1.x + 3 * u * t * t * c2.x + t * t * t * p3.x,
      y: u * u * u * p0.y + 3 * u * u * t * c1.y + 3 * u * t * t * c2.y + t * t * t * p3.y,
    })
  }
  return out
}

// ---------------------------------------------------------------------------
// Custom board placement
// ---------------------------------------------------------------------------

export interface BoardFillResult {
  /** top-left positions for every device (saved + auto-placed) */
  positions: Record<number, { x: number; y: number }>
  /** centre points for every device (edge handle picking / curves) */
  centres: Record<number, { x: number; y: number }>
}

export function rectsOverlap(
  a: { x: number; y: number; w: number; h: number },
  b: { x: number; y: number; w: number; h: number },
  gap = 0,
): boolean {
  return (
    a.x < b.x + b.w + gap &&
    a.x + a.w + gap > b.x &&
    a.y < b.y + b.h + gap &&
    a.y + a.h + gap > b.y
  )
}

/**
 * Resolves positions for a custom board:
 * - devices with a saved top-left coordinate use it verbatim;
 * - the rest are auto-placed: evenly on a ring around the origin when the
 *   board is empty, or on the first free slot of expanding rings around the
 *   saved nodes' centroid so they never overlap saved cards.
 */
export function fillBoardPositions(
  devices: Device[],
  saved: Record<string, { x: number; y: number }>,
  opts: { nodeW?: number; nodeH?: number; gap?: number } = {},
): BoardFillResult {
  const w = opts.nodeW ?? NODE_W
  const h = opts.nodeH ?? NODE_H
  const gap = opts.gap ?? 36
  const positions: Record<number, { x: number; y: number }> = {}
  const centres: Record<number, { x: number; y: number }> = {}
  const occupied: { x: number; y: number; w: number; h: number }[] = []
  const unsaved: Device[] = []
  const savedCentres: Point[] = []

  for (const d of devices) {
    const s = saved[String(d.id)]
    if (s && Number.isFinite(s.x) && Number.isFinite(s.y)) {
      const pos = { x: Math.round(s.x), y: Math.round(s.y) }
      positions[d.id] = pos
      const c = { x: pos.x + w / 2, y: pos.y + h / 2 }
      centres[d.id] = c
      savedCentres.push(c)
      occupied.push({ x: pos.x, y: pos.y, w, h })
    } else {
      unsaved.push(d)
    }
  }

  if (unsaved.length === 0) return { positions, centres }

  const origin: Point =
    savedCentres.length > 0
      ? {
          x: savedCentres.reduce((s, c) => s + c.x, 0) / savedCentres.length,
          y: savedCentres.reduce((s, c) => s + c.y, 0) / savedCentres.length,
        }
      : { x: 0, y: 0 }

  const place = (id: number, c: Point) => {
    const pos = { x: Math.round(c.x - w / 2), y: Math.round(c.y - h / 2) }
    positions[id] = pos
    centres[id] = { x: pos.x + w / 2, y: pos.y + h / 2 }
    occupied.push({ x: pos.x, y: pos.y, w, h })
  }

  if (savedCentres.length === 0) {
    // Empty board: radial ring (single node sits at the origin).
    const pts = unsaved.length === 1 ? [{ x: 0, y: 0 }] : ringPoints(unsaved.length, 300, 340)
    unsaved.forEach((d, i) => place(d.id, pts[i] ?? { x: 0, y: 0 }))
    return { positions, centres }
  }

  // Free-slot search on expanding rings around the saved centroid.
  const fits = (c: Point): boolean => {
    const rect = { x: c.x - w / 2, y: c.y - h / 2, w, h }
    if (Math.abs(rect.x) > 20000 || Math.abs(rect.y) > 20000) return false
    for (const o of occupied) if (rectsOverlap(rect, o, gap)) return false
    return true
  }
  for (const d of unsaved) {
    let found: Point | null = null
    for (let ring = 0; ring < 24 && !found; ring++) {
      const r = ring === 0 ? 0 : 340 + (ring - 1) * 250
      const steps = ring === 0 ? 1 : 18
      for (let k = 0; k < steps; k++) {
        const ang = -Math.PI / 2 + (2 * Math.PI * k) / steps + (ring % 2 ? Math.PI / steps : 0)
        const cand = { x: origin.x + Math.cos(ang) * r, y: origin.y + Math.sin(ang) * r }
        if (fits(cand)) {
          found = cand
          break
        }
      }
    }
    place(d.id, found ?? { x: origin.x, y: origin.y })
  }
  return { positions, centres }
}
