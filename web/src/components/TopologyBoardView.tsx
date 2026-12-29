import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Background,
  BackgroundVariant,
  Controls,
  MiniMap,
  ReactFlow,
  ViewportPortal,
  useReactFlow,
  type Edge,
  type EdgeTypes,
  type Node,
  type NodeChange,
  type NodeTypes,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { Check, Eye, EyeOff, LoaderCircle, Lock, RotateCcw, Save, Search, Trash2, Unlock, X } from 'lucide-react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import type { Device, TopologyBoard } from '../api/types'
import { updateBoard, errorMessage } from '../api/client'
import { queryKeys } from '../hooks/queries'
import { TAILNET_COLOR, deviceTitle, isTailnet } from '../lib/deviceMeta'
import {
  fillBoardPositions,
  layoutDevices,
  LAYOUT_LABELS,
  NODE_H,
  NODE_W,
  pickHandles,
  radialCurve,
  type LayoutMode,
} from '../lib/layout'
import { groupForDeviceId, memberTitle, type DeviceGroup } from '../lib/deviceGroups'
import { groupNodeFields, lanGroupNodeHeight } from './topologyGraph'
import { DeviceNode, type DeviceNodeData } from './DeviceNode'
import { LanternEdge, type LanternEdgeData } from './LanternEdge'
import { useToast } from './Toast'
import type { MenuItem } from './ContextMenu'
import { useLongPress } from '../lib/useLongPress'

const nodeTypes: NodeTypes = { device: DeviceNode }
const edgeTypes: EdgeTypes = { lantern: LanternEdge }

const LOCK_KEY = 'lantern:topology-board-lock'
const ZERO = { x: 0, y: 0 }

function readLocked(): boolean {
  try {
    return window.localStorage.getItem(LOCK_KEY) === '1'
  } catch {
    return false
  }
}

function writeLocked(v: boolean) {
  try {
    window.localStorage.setItem(LOCK_KEY, v ? '1' : '0')
  } catch {
    /* storage unavailable */
  }
}

type SaveState = 'idle' | 'saving' | 'saved' | 'error'

export interface BoardCanvasProps {
  board: TopologyBoard
  /** LAN devices only (custom boards show LAN devices) */
  devices: Device[]
  /** Merge groups for the LAN devices (primary anchor + members + link). */
  groups?: DeviceGroup[]
  layoutMode: LayoutMode
  hoveredId: number | null
  focusedId: number | null
  pulseKeys: Record<number, number>
  onHover: (id: number | null) => void
  onFocus: (id: number) => void
  onDoubleClickDevice: (device: Device) => void
  onDeviceContextMenu: (e: React.MouseEvent, device: Device, extraItems?: MenuItem[]) => void
  onPaneContextMenu: (point: { x: number; y: number }) => void
  onPaneClick: () => void
  onEdgeHover: (sourceId: number | null) => void
}

/**
 * Free-placement canvas for a custom board. Shows all LAN devices with a star
 * of bezier edges from the gateway; node positions come from the board's saved
 * coordinates (falling back to an auto ring placement), are dragged freely and
 * saved with a debounced PUT of the full positions map (unsaved devices are
 * omitted so only positions the user placed are persisted).
 */
export function BoardCanvas({
  board,
  devices,
  groups = [],
  layoutMode,
  hoveredId,
  focusedId,
  pulseKeys,
  onHover,
  onFocus,
  onDoubleClickDevice,
  onDeviceContextMenu,
  onPaneContextMenu,
  onPaneClick,
  onEdgeHover,
}: BoardCanvasProps) {
  const { fitView } = useReactFlow()
  const toast = useToast()
  const queryClient = useQueryClient()
  const [locked, setLocked] = useState(readLocked)
  const [savedMap, setSavedMap] = useState<Record<string, { x: number; y: number }>>(() => ({ ...board.positions }))
  const [dragPos, setDragPos] = useState<Record<number, { x: number; y: number }>>({})
  const [saveState, setSaveState] = useState<SaveState>('idle')
  const [resetOpen, setResetOpen] = useState(false)
  const [hidden, setHidden] = useState<string[]>(() => (board.hidden ?? []).slice())
  const [hiddenOpen, setHiddenOpen] = useState(false)
  const [hiddenSaving, setHiddenSaving] = useState(false)
  const [hiddenQuery, setHiddenQuery] = useState('')
  const hiddenSupported = board.hidden_supported !== false
  // Serialized hidden save queue: optimistic local state; at most one PUT in
  // flight and only the latest target is sent next (rapid toggles coalesce).
  // On failure the local state rolls back to the last server-confirmed list.
  const confirmedHiddenRef = useRef<string[]>((board.hidden ?? []).slice())
  const hiddenInFlightRef = useRef(false)
  const queuedHiddenRef = useRef<string[] | null>(null)
  const timerRef = useRef<number | undefined>(undefined)
  const pendingRef = useRef<Record<string, { x: number; y: number }> | null>(null)
  const boardIdRef = useRef(board.id)
  const latestServerPositions = useRef<Record<string, { x: number; y: number }>>(board.positions)
  latestServerPositions.current = board.positions
  const lastAttemptRef = useRef<Record<string, { x: number; y: number }> | null>(null)

  // Reset local state when switching boards.
  useEffect(() => {
    if (boardIdRef.current !== board.id) {
      boardIdRef.current = board.id
      setSavedMap({ ...board.positions })
      setDragPos({})
      setSaveState('idle')
      setResetOpen(false)
      const initialHidden = (board.hidden ?? []).slice()
      confirmedHiddenRef.current = initialHidden
      queuedHiddenRef.current = null
      setHidden(initialHidden)
      setHiddenOpen(false)
      setHiddenQuery('')
    }
  }, [board.id, board.positions, board.hidden])

  // Adopt server-side hidden changes (other tabs / SSE refresh) when idle.
  const hiddenKey = (board.hidden ?? []).join(',')
  const prevHiddenKey = useRef(hiddenKey)
  useEffect(() => {
    if (prevHiddenKey.current === hiddenKey) return
    prevHiddenKey.current = hiddenKey
    if (hiddenInFlightRef.current || queuedHiddenRef.current) return
    const serverHidden = (board.hidden ?? []).slice()
    confirmedHiddenRef.current = serverHidden
    setHidden(serverHidden)
  }, [hiddenKey, board.hidden])

  // Merge server-side positions when someone else updated the board and we're idle.
  const prevUpdatedAt = useRef(board.updated_at)
  useEffect(() => {
    if (prevUpdatedAt.current === board.updated_at) return
    prevUpdatedAt.current = board.updated_at
    if (pendingRef.current) return
    setSavedMap((prev) => {
      const next = { ...prev }
      for (const [k, p] of Object.entries(board.positions)) next[k] = { x: Math.round(p.x), y: Math.round(p.y) }
      return next
    })
  }, [board.updated_at, board.positions])

  const saveMutation = useMutation({
    mutationFn: (positions: Record<string, { x: number; y: number }>) => updateBoard(board.id, { positions }),
    onMutate: () => setSaveState('saving'),
    onSuccess: (updated) => {
      pendingRef.current = null
      setSaveState('saved')
      setSavedMap((prev) => {
        const next: Record<string, { x: number; y: number }> = {}
        for (const [k, p] of Object.entries(updated.positions)) next[k] = { x: Math.round(p.x), y: Math.round(p.y) }
        // Keep local positions for devices not present in the response (should not happen).
        return { ...prev, ...next }
      })
      queryClient.setQueryData(queryKeys.boards, (old: { boards: TopologyBoard[]; count: number } | undefined) => {
        if (!old) return old
        return { ...old, boards: old.boards.map((b) => (b.id === updated.id ? { ...b, ...updated } : b)) }
      })
    },
    onError: (err) => {
      pendingRef.current = null
      setSaveState('error')
      const body = (err as { body?: unknown })?.body
      toast.push(`保存面板位置失败：${errorMessage(body, err instanceof Error ? err.message : '保存失败')}`, 'warn')
    },
  })
  const mutateRef = useRef(saveMutation.mutate)
  mutateRef.current = saveMutation.mutate

  const scheduleSave = useCallback((positions: Record<string, { x: number; y: number }>) => {
    pendingRef.current = positions
    lastAttemptRef.current = positions
    setSaveState('saving')
    if (timerRef.current) window.clearTimeout(timerRef.current)
    timerRef.current = window.setTimeout(() => {
      timerRef.current = undefined
      mutateRef.current(pendingRef.current ?? positions)
    }, 500)
  }, [])

  // Flush a pending debounce on unmount / board switch.
  useEffect(() => {
    return () => {
      if (timerRef.current) {
        window.clearTimeout(timerRef.current)
        timerRef.current = undefined
        const p = pendingRef.current
        if (p) {
          pendingRef.current = null
          void updateBoard(board.id, { positions: p }).catch(() => {})
        }
      }
    }
  }, [board.id])

  // Hidden device ids (local optimistic state; PUT {hidden} only — positions untouched).
  const hiddenSet = useMemo(() => new Set(hidden), [hidden])
  const visibleDevices = useMemo(() => devices.filter((d) => !hiddenSet.has(String(d.id))), [devices, hiddenSet])

  // Sends the latest queued hidden list to the backend. Serialized: while a
  // PUT is in flight, further toggles only update `queuedHiddenRef`; when the
  // PUT settles the newest target is sent (or a failure rolls back to the
  // last server-confirmed list and drops the queue).
  const pumpRef = useRef<() => void>(() => {})
  const pumpHidden = useCallback(() => {
    if (hiddenInFlightRef.current) return
    const next = queuedHiddenRef.current
    if (!next) {
      setHiddenSaving(false)
      return
    }
    queuedHiddenRef.current = null
    hiddenInFlightRef.current = true
    setHiddenSaving(true)
    const forBoardId = board.id
    updateBoard(board.id, { hidden: next })
      .then((updated) => {
        hiddenInFlightRef.current = false
        const serverHidden = (updated.hidden ?? next).slice()
        queryClient.setQueryData(
          queryKeys.boards,
          (old: { boards: TopologyBoard[]; count: number } | undefined) => {
            if (!old) return old
            return {
              ...old,
              boards: old.boards.map((b) =>
                b.id === updated.id
                  ? { ...b, ...updated, hidden: serverHidden, hidden_supported: b.hidden_supported !== false }
                  : b,
              ),
            }
          },
        )
        // Board switched while this PUT was in flight: do not touch the new
        // board's local state (it has already been reset from its own data),
        // but let any toggle queued for the new board proceed.
        if (boardIdRef.current !== forBoardId) {
          if (queuedHiddenRef.current) pumpRef.current()
          else setHiddenSaving(false)
          return
        }
        confirmedHiddenRef.current = serverHidden
        prevHiddenKey.current = serverHidden.join(',')
        // A newer toggle arrived while saving: keep the optimistic newest
        // list (unless the server normalized it away) and send it next.
        if (queuedHiddenRef.current) {
          pumpRef.current()
          return
        }
        setHiddenSaving(false)
        if (serverHidden.join(',') !== next.join(',')) setHidden(serverHidden)
      })
      .catch((err) => {
        hiddenInFlightRef.current = false
        queuedHiddenRef.current = null
        if (boardIdRef.current !== forBoardId) {
          setHiddenSaving(false)
          return
        }
        const rollback = confirmedHiddenRef.current.slice()
        prevHiddenKey.current = rollback.join(',')
        setHiddenSaving(false)
        setHidden(rollback)
        const body = (err as { body?: unknown })?.body
        const status = (err as { status?: number })?.status
        const msg =
          status === 404
            ? '后端不支持隐藏设备（请更新后端）'
            : errorMessage(body, err instanceof Error ? err.message : '保存失败')
        toast.push(`保存隐藏状态失败：${msg}`, 'warn')
      })
  }, [board.id, queryClient, toast])
  pumpRef.current = pumpHidden

  const persistHidden = useCallback(
    (next: string[]) => {
      const sorted = [...new Set(next.filter((v) => /^\d+$/.test(v)))].sort((a, b) => Number(a) - Number(b))
      setHidden(sorted)
      setHiddenSaving(true)
      queuedHiddenRef.current = sorted
      pumpHidden()
    },
    [pumpHidden],
  )

  const hideDevice = useCallback(
    (deviceId: number) => {
      const key = String(deviceId)
      if (hiddenSet.has(key)) return
      persistHidden([...hidden, key])
    },
    [hidden, hiddenSet, persistHidden],
  )

  const showDevice = useCallback(
    (deviceId: string) => {
      persistHidden(hidden.filter((v) => v !== deviceId))
    },
    [hidden, persistHidden],
  )

  const toggleDeviceVisibility = useCallback(
    (deviceId: number) => {
      const key = String(deviceId)
      if (hiddenSet.has(key)) showDevice(key)
      else hideDevice(deviceId)
    },
    [hiddenSet, hideDevice, showDevice],
  )

  const showAllDevices = useCallback(() => {
    if (hidden.length === 0) return
    persistHidden([])
  }, [hidden, persistHidden])

  // Quick "hide all": hide every LAN device currently shown on this board
  // (gateway included — the board then shows its all-hidden empty state with
  // a one-click 全部显示 recovery). Keeps ids of unknown/removed devices so
  // they stay listed in the manager until explicitly cleaned up.
  const hideAllDevices = useCallback(() => {
    const all = devices.map((d) => String(d.id))
    if (all.every((id) => hiddenSet.has(id))) return
    persistHidden([...hidden, ...all])
  }, [devices, hidden, hiddenSet, persistHidden])

  // Drop ids that no longer match any current device (stale/removed/merged
  // member ids) from the saved hidden list.
  const pruneHidden = useCallback(() => {
    const valid = new Set(devices.map((d) => String(d.id)))
    persistHidden(hidden.filter((id) => valid.has(id)))
  }, [devices, hidden, persistHidden])

  const groupOf = useCallback(
    (d: Device): DeviceGroup | null => groupForDeviceId(groups, d.id) ?? null,
    [groups],
  )
  const heightOf = useCallback(
    (d: Device): number => {
      const g = groupOf(d)
      return g ? lanGroupNodeHeight(g, true) : NODE_H
    },
    [groupOf],
  )

  // Effective positions: saved map when present, auto placement otherwise, live drag override.
  const resolved = useMemo(() => {
    const maxH = Math.max(NODE_H, ...visibleDevices.map(heightOf))
    const fill = fillBoardPositions(visibleDevices, savedMap, { nodeH: maxH })
    const positions: Record<number, { x: number; y: number }> = {}
    for (const d of visibleDevices) {
      const s = savedMap[String(d.id)]
      const auto = fill.positions[d.id]
      positions[d.id] = dragPos[d.id] ?? (s ? { x: Math.round(s.x), y: Math.round(s.y) } : auto) ?? ZERO
    }
    return positions
  }, [visibleDevices, savedMap, dragPos, heightOf])

  const centres = useMemo(() => {
    const out: Record<number, { x: number; y: number }> = {}
    for (const d of visibleDevices) {
      const p = resolved[d.id] ?? ZERO
      out[d.id] = { x: p.x + NODE_W / 2, y: p.y + heightOf(d) / 2 }
    }
    return out
  }, [visibleDevices, resolved, heightOf])

  const gateway = useMemo(() => visibleDevices.find((d) => d.is_gateway), [visibleDevices])

  const { nodes, edges } = useMemo(() => {
    const ns: Node<DeviceNodeData>[] = []
    const es: Edge<LanternEdgeData>[] = []
    for (const d of visibleDevices) {
      ns.push({
        id: String(d.id),
        type: 'device',
        position: resolved[d.id] ?? ZERO,
        draggable: !locked,
        data: {
          device: d,
          ...(groupOf(d) ? groupNodeFields(groupOf(d) as DeviceGroup, true) : {}),
          highlighted: hoveredId === d.id || focusedId === d.id,
          dimmed: hoveredId != null && hoveredId !== d.id && !d.is_gateway && hoveredId !== gateway?.id,
          pulseKey: pulseKeys[d.id] ?? 0,
          onHide: hiddenSupported ? hideDevice : undefined,
        },
        zIndex: hoveredId === d.id ? 30 : d.is_gateway ? 10 : 1,
      } as Node<DeviceNodeData>)
    }
    if (gateway) {
      for (const d of visibleDevices) {
        if (d.id === gateway.id) continue
        const from = centres[gateway.id]
        const to = centres[d.id]
        if (!from || !to) continue
        const h = pickHandles(from, to)
        const others = visibleDevices
          .filter((o) => o.id !== d.id && o.id !== gateway.id)
          .map((o) => centres[o.id])
          .filter((p): p is { x: number; y: number } => Boolean(p))
        const curve = radialCurve(from, to, {
          fromSize: { w: NODE_W, h: heightOf(gateway) },
          toSize: { w: NODE_W, h: heightOf(d) },
          otherSize: { w: NODE_W, h: Math.max(NODE_H, ...visibleDevices.map(heightOf)) },
          others,
        })
        const related = hoveredId === gateway.id || hoveredId === d.id
        es.push({
          id: `board-edge-${gateway.id}-${d.id}`,
          source: String(gateway.id),
          target: String(d.id),
          sourceHandle: h.sourceHandle,
          targetHandle: h.targetHandle,
          type: 'lantern',
          selectable: false,
          focusable: false,
          zIndex: 0,
          data: {
            online: groupOf(d)?.online ?? d.online,
            highlighted: related,
            dimmed: hoveredId != null && !related,
            curve,
          },
        })
      }
    }
    return { nodes: ns, edges: es }
  }, [visibleDevices, resolved, centres, gateway, locked, hoveredId, focusedId, pulseKeys, hiddenSupported, hideDevice, groupOf, heightOf])

  // React Flow owns drag updates; we only need to mirror position changes into
  // local state so edges follow live. React Flow keeps its own store for the
  // node positions while dragging, so onNodesChange just records drag moves.
  const onNodesChange = useCallback((changes: NodeChange<Node<DeviceNodeData>>[]) => {
    let moved = false
    let patch: Record<number, { x: number; y: number }> = {}
    for (const c of changes) {
      if (c.type === 'position' && c.position) {
        const id = Number(c.id)
        patch[id] = { x: Math.round(c.position.x), y: Math.round(c.position.y) }
        moved = true
      }
    }
    if (moved) setDragPos((prev) => ({ ...prev, ...patch }))
  }, [])

  const handleDragStop = useCallback(
    (_e: React.MouseEvent | MouseEvent | TouchEvent, node: Node<DeviceNodeData>) => {
      if (node.type !== 'device') return
      const id = Number(node.id)
      if (!Number.isFinite(id)) return
      const pos = { x: Math.round(node.position.x), y: Math.round(node.position.y) }
      setDragPos((prev) => ({ ...prev, [id]: pos }))
      // Merge server-side positions (e.g. unknown device ids, or coordinates
      // saved from another tab) so a full-map PUT never drops them.
      const merged: Record<string, { x: number; y: number }> = { ...latestServerPositions.current }
      setSavedMap((prev) => {
        for (const [k, p] of Object.entries(prev)) merged[k] = { x: Math.round(p.x), y: Math.round(p.y) }
        merged[String(id)] = pos
        scheduleSave(merged)
        return merged
      })
    },
    [scheduleSave],
  )

  const onNodeClick = useCallback(
    (_: React.MouseEvent, n: Node) => {
      const id = Number(n.id)
      if (!Number.isFinite(id) || n.type !== 'device') return
      onFocus(id)
    },
    [onFocus],
  )

  const onNodeDoubleClick = useCallback(
    (_: React.MouseEvent, n: Node) => {
      const d = devices.find((x) => x.id === Number(n.id))
      if (d) onDoubleClickDevice(d)
    },
    [devices, onDoubleClickDevice],
  )

  const onNodeContextMenu = useCallback(
    (e: React.MouseEvent, n: Node) => {
      e.preventDefault()
      const d = devices.find((x) => x.id === Number(n.id))
      if (!d) {
        onPaneContextMenu({ x: e.clientX, y: e.clientY })
        return
      }
      onFocus(d.id)
      const extra: MenuItem[] = hiddenSupported
        ? [
            {
              id: 'board-hide',
              label: '在此面板隐藏该设备',
              icon: EyeOff,
              separatorBefore: true,
              onSelect: () => hideDevice(d.id),
            },
          ]
        : []
      onDeviceContextMenu(e, d, extra)
    },
    [devices, hiddenSupported, hideDevice, onFocus, onDeviceContextMenu, onPaneContextMenu],
  )

  const toggleLock = () => {
    setLocked((v) => {
      const next = !v
      writeLocked(next)
      return next
    })
  }

  const runReset = () => {
    setResetOpen(true)
  }

  const confirmReset = () => {
    setResetOpen(false)
    setDragPos({})
    setSavedMap({})
    scheduleSave({})
  }

  const retrySave = () => {
    const p = pendingRef.current ?? lastAttemptRef.current
    if (p) scheduleSave(p)
  }

  const applyAutoLayout = () => {
    const heights: Record<number, number> = {}
    for (const d of devices) heights[d.id] = heightOf(d)
    const layout = layoutDevices(devices, layoutMode, { heights })
    const next: Record<string, { x: number; y: number }> = {}
    for (const d of devices) {
      const p = layout.positions[d.id]
      if (p) next[String(d.id)] = { x: Math.round(p.x), y: Math.round(p.y) }
    }
    setDragPos({})
    setSavedMap(next)
    scheduleSave(next)
    window.setTimeout(() => void fitView({ padding: devices.length >= 15 ? 0.08 : 0.16, duration: 400, maxZoom: 1.1 }), 60)
    toast.push('已应用自动布局到当前面板', 'success')
  }

  // Refit on board switch / device count change.
  const deviceCount = devices.length
  useEffect(() => {
    const t = window.setTimeout(
      () => void fitView({ padding: deviceCount >= 15 ? 0.08 : 0.16, duration: 400, maxZoom: 1.1 }),
      60,
    )
    return () => window.clearTimeout(t)
  }, [board.id, deviceCount, fitView])

  // Touch long-press = right-click (opens the device / pane context menu).
  const boardLongPress = useLongPress(({ nodeId, x, y }) => {
    const d = nodeId ? devices.find((v) => String(v.id) === nodeId) : null
    if (!d) {
      onPaneContextMenu({ x, y })
      return
    }
    onFocus(d.id)
    const extra: MenuItem[] = hiddenSupported
      ? [
          {
            id: 'board-hide',
            label: '在此面板隐藏该设备',
            icon: EyeOff,
            separatorBefore: true,
            onSelect: () => hideDevice(d.id),
          },
        ]
      : []
    onDeviceContextMenu({ clientX: x, clientY: y } as unknown as React.MouseEvent, d, extra)
  })

  return (
    <div className="relative h-full w-full" data-topology-tab="board">
      {/* Ambient background glows */}
      <div className="pointer-events-none absolute inset-0 overflow-hidden">
        <div className="animate-float-slow absolute -top-32 left-1/4 h-[420px] w-[420px] rounded-full bg-cyan-500/10 blur-[110px]" />
        <div className="absolute top-1/3 -right-24 h-[380px] w-[380px] rounded-full bg-violet-600/10 blur-[120px]" />
      </div>

      {/* Board toolbar — scrollable row on phones, centred pill on md+ */}
      <div className="touch-scroll no-scrollbar pointer-events-auto absolute top-[52px] right-2 left-2 z-10 flex items-center gap-2 overflow-x-auto md:pointer-events-none md:top-[58px] md:right-auto md:left-1/2 md:-translate-x-1/2 md:overflow-visible">
        <div
          className="glass pointer-events-auto flex shrink-0 items-center gap-1 rounded-full p-1"
          data-testid="board-toolbar"
        >
          {hiddenSupported && (
            <BoardToolButton
              active={hiddenOpen || hidden.length > 0}
              onClick={() => setHiddenOpen((v) => !v)}
              icon={hidden.length > 0 ? <EyeOff size={12} /> : <Eye size={12} />}
              label={`节点显示 (${visibleDevices.length}/${devices.length})`}
              title={
                hidden.length > 0
                  ? `快速设置各节点是否显示：当前面板已隐藏 ${hidden.length} 项，显示 ${visibleDevices.length}/${devices.length} 台局域网设备`
                  : `快速设置各节点是否显示：当前面板显示全部 ${devices.length} 台局域网设备`
              }
              testId="board-hidden-toggle"
              labelTestId="board-visibility-toggle"
            />
          )}
          <BoardToolButton
            active={locked}
            onClick={toggleLock}
            icon={locked ? <Lock size={12} /> : <Unlock size={12} />}
            label={locked ? '已锁定' : '锁定位置'}
            title={locked ? '已锁定节点位置（点击解锁后可拖动）' : '锁定节点位置，防止误拖动'}
            testId="board-lock-toggle"
          />
          <BoardToolButton
            onClick={runReset}
            icon={<RotateCcw size={12} />}
            label="重置位置"
            title="清空本面板保存的坐标，恢复自动落位"
            testId="board-reset"
          />
          <BoardToolButton
            onClick={applyAutoLayout}
            icon={<Save size={12} />}
            label={`应用${LAYOUT_LABELS[layoutMode]}`}
            title={`把当前「${layoutMode}」自动布局坐标写入本面板并保存`}
            testId="board-apply-layout"
          />
        </div>
        {/* Save status chip */}
        <div
          className={[
            'glass pointer-events-auto flex shrink-0 items-center gap-1.5 rounded-full px-2.5 py-1.5 text-[11px]',
            saveState === 'error'
              ? 'text-rose-200'
              : saveState === 'saving'
                ? 'text-cyan-200'
                : 'text-slate-300',
          ].join(' ')}
          data-testid="board-save-status"
          data-state={saveState}
          title={
            saveState === 'saved'
              ? '位置已保存到服务器'
              : saveState === 'saving'
                ? '正在保存位置…'
                : saveState === 'error'
                  ? '保存失败，点击重试'
                  : '拖动节点后自动保存'
          }
        >
          {saveState === 'saving' ? (
            <>
              <LoaderCircle size={11} className="animate-spin" /> 保存中…
            </>
          ) : saveState === 'saved' ? (
            <>
              <Check size={11} className="text-emerald-300" /> 已保存
            </>
          ) : saveState === 'error' ? (
            <button type="button" onClick={retrySave} className="flex items-center gap-1 hover:underline">
              <X size={11} /> 保存失败 · 重试
            </button>
          ) : (
            <>
              <Save size={11} className="text-slate-500" /> 自动保存
            </>
          )}
        </div>
      </div>

      {/* Node visibility popover: every LAN device (one row per merge group)
          with a show/hide switch, plus stale hidden ids for cleanup. */}
      {hiddenOpen && hiddenSupported && (() => {
        const deviceIds = new Set(devices.map((d) => String(d.id)))
        const staleHidden = hidden.filter((id) => !deviceIds.has(id))
        const q = hiddenQuery.trim().toLowerCase()
        const filteredDevices = q
          ? devices.filter((d) => {
              const g = groupOf(d)
              const hay = [
                deviceTitle(d),
                d.hostname,
                d.name,
                d.ip,
                d.mac,
                String(d.id),
                ...(g ? [g.displayIp, ...g.ips, ...g.members.map((m) => memberTitle(m))] : []),
              ]
                .filter(Boolean)
                .join(' ')
                .toLowerCase()
              return hay.includes(q)
            })
          : devices
        const shownHiddenCount = devices.filter((d) => hiddenSet.has(String(d.id))).length
        return (
        <>
          <div className="fixed inset-0 z-[9]" onClick={() => setHiddenOpen(false)} data-testid="board-hidden-backdrop" />
          <div
            className="glass-strong absolute top-[96px] right-3 left-3 z-20 max-h-[calc(100%-120px)] overflow-y-auto rounded-2xl p-3 shadow-[0_20px_60px_-20px_rgba(0,0,0,0.9)] md:top-[98px] md:right-auto md:left-1/2 md:w-[min(92vw,360px)] md:max-w-none md:-translate-x-1/2"
            data-testid="board-hidden-panel"
          >
            <div className="flex items-center justify-between gap-2">
              <div className="flex items-center gap-1.5 text-[12.5px] font-semibold text-slate-100">
                <Eye size={14} className="text-violet-200" />
                节点显示
                <span
                  className="rounded-full bg-white/[0.07] px-1.5 py-px font-mono text-[10px] text-slate-300"
                  data-testid="board-visibility-count"
                >
                  {visibleDevices.length}/{devices.length}
                </span>
                {hidden.length > 0 && (
                  <span
                    className="rounded-full bg-violet-400/20 px-1.5 py-px font-mono text-[10px] text-violet-100"
                    data-testid="board-visibility-hidden-badge"
                  >
                    已隐藏 {hidden.length}
                  </span>
                )}
                {hiddenSaving && <LoaderCircle size={11} className="animate-spin text-cyan-300" data-testid="board-hidden-saving" />}
              </div>
              <button
                type="button"
                onClick={() => setHiddenOpen(false)}
                data-testid="board-hidden-close"
                className="flex h-6 w-6 shrink-0 items-center justify-center rounded-full text-slate-400 hover:bg-white/[0.07] hover:text-slate-100"
                aria-label="关闭"
              >
                <X size={13} />
              </button>
            </div>
            <div className="mt-1.5 text-[10.5px] leading-relaxed text-slate-500">
              逐个切换当前面板中各局域网节点是否显示；隐藏只作用于当前面板，不影响「局域网」「Tailscale」拓扑。隐藏设备的已保存坐标会保留。
            </div>
            {devices.length > 0 && (
              <div className="relative mt-2">
                <Search size={11} className="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 text-slate-500" />
                <input
                  type="search"
                  value={hiddenQuery}
                  onChange={(e) => setHiddenQuery(e.target.value)}
                  placeholder="搜索名称 / IP / 成员"
                  aria-label="搜索节点"
                  data-testid="board-visibility-search"
                  className="w-full rounded-xl border border-white/8 bg-white/[0.03] py-1.5 pr-2.5 pl-7 text-[11.5px] text-slate-200 placeholder:text-slate-500 focus:border-violet-300/40 focus:outline-none"
                />
              </div>
            )}
            {/* Quick actions */}
            <div className="mt-2 flex items-center justify-between gap-2">
              <span className="text-[10.5px] text-slate-500" data-testid="board-visibility-summary">
                {devices.length > 0
                  ? `共 ${devices.length} 个节点 · 显示 ${visibleDevices.length} · 隐藏 ${shownHiddenCount}`
                  : '尚未发现局域网设备'}
              </span>
              <div className="flex shrink-0 items-center gap-1.5">
                {devices.length > 0 && shownHiddenCount < devices.length && (
                  <button
                    type="button"
                    onClick={hideAllDevices}
                    data-testid="board-hidden-hide-all"
                    className="flex shrink-0 items-center gap-1 rounded-lg border border-white/12 bg-white/[0.04] px-2.5 py-1 text-[11px] text-slate-300 transition-colors hover:border-rose-300/40 hover:bg-rose-400/10 hover:text-rose-100 disabled:opacity-50"
                  >
                    <EyeOff size={11} /> 全部隐藏
                  </button>
                )}
                {hidden.length > 0 && (
                  <button
                    type="button"
                    onClick={showAllDevices}
                    data-testid="board-hidden-show-all"
                    className="flex shrink-0 items-center gap-1 rounded-lg border border-violet-300/30 bg-violet-400/12 px-2.5 py-1 text-[11px] text-violet-100 transition-colors hover:border-violet-300/55 hover:bg-violet-400/20 disabled:opacity-50"
                  >
                    <Eye size={11} /> 全部显示
                  </button>
                )}
              </div>
            </div>
            {devices.length === 0 ? (
              <div
                className="mt-2.5 rounded-xl border border-white/8 bg-white/[0.02] px-3 py-4 text-center text-[11.5px] text-slate-500"
                data-testid="board-hidden-empty"
              >
                当前还没有局域网设备可设置。扫描到设备后即可在这里逐个显示或隐藏。
              </div>
            ) : filteredDevices.length === 0 ? (
              <div
                className="mt-2.5 rounded-xl border border-white/8 bg-white/[0.02] px-3 py-4 text-center text-[11.5px] text-slate-500"
                data-testid="board-visibility-no-match"
              >
                没有匹配「{hiddenQuery.trim()}」的节点
              </div>
            ) : (
              <ul className="mt-2.5 flex max-h-[min(46vh,300px)] flex-col gap-1 overflow-y-auto pr-0.5" data-testid="board-hidden-list">
                {filteredDevices.map((d) => {
                  const id = String(d.id)
                  const isHidden = hiddenSet.has(id)
                  const g = groupOf(d)
                  const online = g ? g.online : d.online
                  const memberCount = g ? g.members.length : 0
                  return (
                    <li
                      key={id}
                      data-testid="board-visibility-row"
                      data-visibility-row-id={id}
                      data-device-id={id}
                      data-visible={isHidden ? '0' : '1'}
                      className={[
                        'flex items-center gap-2 rounded-xl border px-2.5 py-1.5 transition-colors',
                        isHidden
                          ? 'border-violet-300/20 bg-violet-400/[0.06]'
                          : 'border-white/6 bg-white/[0.025]',
                      ].join(' ')}
                    >
                      {/* Legacy `board-hidden-row` wrapper: present only on hidden
                          rows (the old manager listed only hidden devices), so
                          old `board-hidden-row` / `board-hidden-show` selectors keep
                          matching the same rows they used to. */}
                      <div
                        data-testid={isHidden ? 'board-hidden-row' : undefined}
                        data-device-id={isHidden ? id : undefined}
                        className="flex min-w-0 flex-1 items-center gap-2"
                      >
                        <span
                          className={[
                            'flex h-7 w-7 shrink-0 items-center justify-center rounded-lg text-[11px]',
                            isHidden ? 'bg-violet-400/12 text-violet-200' : 'bg-cyan-400/12 text-cyan-200',
                          ].join(' ')}
                        >
                          {isHidden ? <EyeOff size={12} /> : <Eye size={12} />}
                        </span>
                        <div className="min-w-0 flex-1">
                          <div
                            className={[
                              'truncate text-[12px] font-medium',
                              isHidden ? 'text-slate-400 line-through decoration-slate-500/60' : 'text-slate-200',
                            ].join(' ')}
                            title={deviceTitle(d)}
                          >
                            {deviceTitle(d)}
                            {memberCount > 0 && (
                              <span className="ml-1.5 rounded bg-sky-400/15 px-1 py-px font-mono text-[9.5px] font-normal text-sky-200 no-underline">
                                合并 +{memberCount}
                              </span>
                            )}
                          </div>
                          <div className="flex items-center gap-1.5 truncate font-mono text-[10px] text-slate-500">
                            <span className="truncate">{d.ip || d.mac || `#${id}`}</span>
                            <span className={online ? 'shrink-0 font-sans text-emerald-300/80' : 'shrink-0 font-sans text-slate-500'}>
                              {online ? '在线' : '离线'}
                            </span>
                            {d.is_gateway && <span className="shrink-0 font-sans text-cyan-300/80">网关</span>}
                          </div>
                        </div>
                        {isHidden && (
                          <button
                            type="button"
                            onClick={() => showDevice(id)}
                            data-testid="board-hidden-show"
                            className="flex shrink-0 items-center gap-1 rounded-lg border border-cyan-300/30 bg-cyan-400/10 px-2.5 py-1 text-[11px] text-cyan-100 transition-colors hover:border-cyan-300/55 hover:bg-cyan-400/20 disabled:opacity-50"
                          >
                            <Eye size={11} /> 显示
                          </button>
                        )}
                      </div>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={!isHidden}
                        aria-label={`${isHidden ? '显示' : '隐藏'} ${deviceTitle(d)}`}
                        title={isHidden ? '点击显示该节点' : '点击隐藏该节点'}
                        onClick={() => toggleDeviceVisibility(d.id)}
                        data-testid={`board-visibility-toggle-${id}`}
                        data-visible={isHidden ? '0' : '1'}
                        className={[
                          'relative h-5 w-9 shrink-0 rounded-full border transition-colors',
                          isHidden
                            ? 'border-white/15 bg-white/[0.06]'
                            : 'border-cyan-300/45 bg-cyan-400/35',
                        ].join(' ')}
                      >
                        <span
                          className={[
                            'absolute top-1/2 h-3.5 w-3.5 -translate-y-1/2 rounded-full shadow transition-all',
                            isHidden ? 'left-0.5 bg-slate-400' : 'right-0.5 bg-cyan-100',
                          ].join(' ')}
                        />
                      </button>
                    </li>
                  )
                })}
              </ul>
            )}
            {/* Stale hidden ids: devices removed/merged away while still in the saved hidden list */}
            {staleHidden.length > 0 && (
              <div
                className="mt-2.5 rounded-xl border border-amber-300/20 bg-amber-400/[0.05] px-2.5 py-2"
                data-testid="board-hidden-stale"
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[10.5px] leading-snug text-amber-100/85">
                    {staleHidden.length} 项已失效（设备已不在当前列表中：{staleHidden.map((id) => `#${id}`).join('、')}）
                  </span>
                  <button
                    type="button"
                    onClick={pruneHidden}
                    data-testid="board-hidden-prune"
                    className="flex shrink-0 items-center gap-1 rounded-lg border border-amber-300/30 bg-amber-400/10 px-2.5 py-1 text-[11px] text-amber-100 transition-colors hover:border-amber-300/55 hover:bg-amber-400/20 disabled:opacity-50"
                  >
                    <Trash2 size={11} /> 清理失效项
                  </button>
                </div>
              </div>
            )}
            {hidden.length > 0 && (
              <div className="mt-2.5 border-t border-white/6 pt-2.5 text-[10.5px] text-slate-500">
                恢复后节点回到原保存坐标或自动落位；「全部显示」会清空本面板的隐藏列表。
              </div>
            )}
          </div>
        </>
        )
      })()}

      {/* All devices hidden empty state */}
      {hiddenSupported && visibleDevices.length === 0 && devices.length > 0 && (
        <div className="pointer-events-none absolute inset-0 z-[3] flex items-center justify-center p-6">
          <div className="glass pointer-events-auto flex max-w-[420px] flex-col items-center gap-3 rounded-2xl px-7 py-7 text-center" data-testid="board-all-hidden">
            <div className="flex h-12 w-12 items-center justify-center rounded-full border border-violet-300/30 bg-violet-400/10 text-violet-200">
              <EyeOff size={22} />
            </div>
            <div className="text-[14px] font-semibold text-slate-100">当前面板所有设备均已隐藏</div>
            <div className="text-[12px] leading-relaxed text-slate-400">
              共隐藏 {hidden.length} 台设备；隐藏只影响本面板，内置「局域网」拓扑仍显示全部设备。
            </div>
            <div className="mt-0.5 flex items-center gap-2">
              <button
                type="button"
                onClick={showAllDevices}
                data-testid="board-all-hidden-show-all"
                className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-3.5 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90"
              >
                <Eye size={13} /> 全部显示
              </button>
              <button
                type="button"
                onClick={() => setHiddenOpen(true)}
                data-testid="board-all-hidden-manage"
                className="flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-3.5 py-1.5 text-[12px] text-slate-200 hover:border-violet-300/40 hover:text-violet-100"
              >
                管理节点显示
              </button>
            </div>
          </div>
        </div>
      )}

      <div className="absolute inset-0 z-[1]" ref={boardLongPress}>
      <ReactFlow
        key={board.id}
        nodes={nodes}
        edges={edges}
        nodeTypes={nodeTypes}
        edgeTypes={edgeTypes}
        onNodesChange={onNodesChange}
        nodesDraggable={!locked}
        nodesConnectable={false}
        edgesFocusable={false}
        elementsSelectable
        fitView
        fitViewOptions={{ padding: devices.length >= 15 ? 0.08 : 0.16, maxZoom: 1.1 }}
        minZoom={0.2}
        maxZoom={1.8}
        proOptions={{ hideAttribution: true }}
        defaultEdgeOptions={{ type: 'lantern' }}
        onNodeMouseEnter={(_, n) => {
          const id = Number(n.id)
          if (Number.isFinite(id) && n.type === 'device') onHover(id)
        }}
        onNodeMouseLeave={() => onHover(null)}
        onNodeClick={onNodeClick}
        onNodeDoubleClick={onNodeDoubleClick}
        onNodeDragStart={() => {
          if (saveState !== 'saving') setSaveState('idle')
        }}
        onNodeDragStop={handleDragStop}
        onNodeContextMenu={onNodeContextMenu}
        onPaneContextMenu={(e) => {
          e.preventDefault()
          onPaneContextMenu({ x: e.clientX, y: e.clientY })
        }}
        onPaneClick={onPaneClick}
        onEdgeMouseEnter={(_, edge) => {
          const src = Number(edge.source)
          onEdgeHover(Number.isFinite(src) ? src : null)
        }}
        onEdgeClick={() => {}}
        onEdgeMouseLeave={() => onEdgeHover(null)}
        className="relative h-full w-full"
      >
        <Background variant={BackgroundVariant.Dots} gap={26} size={1.2} color="rgb(148 163 184 / 0.22)" />
        {/* Core zone reference ring at flow origin (pointer-events disabled) */}
        <ViewportPortal>
          <div
            data-testid="board-core-zone"
            style={{
              position: 'absolute',
              left: -280,
              top: -280,
              width: 560,
              height: 560,
              borderRadius: '50%',
              border: '1.5px dashed rgba(103, 232, 249, 0.26)',
              background:
                'radial-gradient(circle, rgba(34, 211, 238, 0.055) 0%, rgba(34, 211, 238, 0.015) 55%, transparent 72%)',
              pointerEvents: 'none',
            }}
          >
            <div
              style={{
                position: 'absolute',
                left: '50%',
                top: 14,
                transform: 'translateX(-50%)',
                whiteSpace: 'nowrap',
                fontSize: 11,
                letterSpacing: '0.08em',
                color: 'rgba(165, 243, 252, 0.55)',
              }}
            >
              核心区 · 放置常用节点
            </div>
          </div>
        </ViewportPortal>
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
            if (isTailnet(d)) return TAILNET_COLOR
            return d.is_gateway ? '#67e8f9' : '#60a5fa'
          }}
          nodeStrokeWidth={0}
          nodeBorderRadius={4}
          style={{ width: 168, height: 112 }}
        />
      </ReactFlow>
      </div>

      {/* Hint */}
      <div className="pointer-events-none absolute right-4 bottom-4 z-10 hidden text-[11px] text-slate-500 md:block">
        拖动节点自由摆放（自动保存）· 双击节点重命名 · 右键打开操作菜单
      </div>
      {/* Phones have no hover/right-click: long-press opens the menu, tap shows the action bar */}
      <div className="pointer-events-none absolute bottom-3 left-3 z-10 text-[10.5px] text-slate-500 md:hidden">
        长按节点或画布可打开操作菜单
      </div>

      {/* Reset confirmation */}
      {resetOpen && (
        <div
          className="fixed inset-0 z-[900] flex items-center justify-center bg-black/60 p-4 backdrop-blur-sm"
          onMouseDown={(e) => {
            if (e.target === e.currentTarget) setResetOpen(false)
          }}
          role="dialog"
          aria-modal="true"
          data-testid="board-reset-dialog"
        >
          <div className="glass-strong max-h-[calc(100dvh-1rem)] w-full max-w-[min(380px,calc(100vw-1rem))] overflow-y-auto rounded-2xl p-5">
            <div className="text-[14px] font-semibold text-slate-100">重置面板位置？</div>
            <div className="mt-1.5 text-[12px] leading-relaxed text-slate-400">
              将清空「{board.name}」保存的所有节点坐标，所有设备回到自动落位（未保存的坐标无法恢复）。
            </div>
            <div className="mt-4 flex items-center justify-end gap-2">
              <button
                type="button"
                onClick={() => setResetOpen(false)}
                data-testid="board-reset-cancel"
                className="rounded-xl border border-white/10 bg-white/[0.04] px-3.5 py-1.5 text-[12px] text-slate-300 hover:border-white/25 hover:text-slate-100"
              >
                取消
              </button>
              <button
                type="button"
                onClick={confirmReset}
                data-testid="board-reset-confirm"
                className="rounded-xl bg-gradient-to-r from-rose-400 to-rose-500 px-4 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90"
              >
                确认重置
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

function BoardToolButton({
  active,
  onClick,
  icon,
  label,
  title,
  testId,
  labelTestId,
  badge,
}: {
  active?: boolean
  onClick: () => void
  icon: React.ReactNode
  label: string
  title: string
  testId: string
  /** Optional secondary test id on the label span (same button, compat alias). */
  labelTestId?: string
  badge?: number
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      title={title}
      data-testid={testId}
      aria-pressed={active}
      className={[
        'flex items-center gap-1.5 rounded-full px-2.5 py-1.5 text-[11px] transition-colors',
        active
          ? 'bg-violet-400/22 text-violet-100 ring-1 ring-violet-300/45'
          : 'text-slate-300 hover:bg-white/[0.07] hover:text-slate-100',
      ].join(' ')}
    >
      {icon}
      <span data-testid={labelTestId} className="whitespace-nowrap">{label}</span>
      {badge != null && badge > 0 && (
        <span className="rounded-full bg-violet-400/25 px-1.5 py-px font-mono text-[10px] text-violet-100">{badge}</span>
      )}
    </button>
  )
}
