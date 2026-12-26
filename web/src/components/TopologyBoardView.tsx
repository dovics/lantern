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
import { Check, LoaderCircle, Lock, RotateCcw, Save, Unlock, X } from 'lucide-react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import type { Device, TopologyBoard } from '../api/types'
import { updateBoard, errorMessage } from '../api/client'
import { queryKeys } from '../hooks/queries'
import { TAILNET_COLOR, isTailnet } from '../lib/deviceMeta'
import {
  NODE_H,
  NODE_W,
  fillBoardPositions,
  layoutDevices,
  LAYOUT_LABELS,
  pickHandles,
  radialCurve,
  type LayoutMode,
} from '../lib/layout'
import { DeviceNode, type DeviceNodeData } from './DeviceNode'
import { LanternEdge, type LanternEdgeData } from './LanternEdge'
import { useToast } from './Toast'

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
  layoutMode: LayoutMode
  hoveredId: number | null
  focusedId: number | null
  pulseKeys: Record<number, number>
  onHover: (id: number | null) => void
  onFocus: (id: number) => void
  onDoubleClickDevice: (device: Device) => void
  onDeviceContextMenu: (e: React.MouseEvent, device: Device) => void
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
    }
  }, [board.id, board.positions])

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

  // Effective positions: saved map when present, auto placement otherwise, live drag override.
  const resolved = useMemo(() => {
    const fill = fillBoardPositions(devices, savedMap)
    const positions: Record<number, { x: number; y: number }> = {}
    for (const d of devices) {
      const s = savedMap[String(d.id)]
      const auto = fill.positions[d.id]
      positions[d.id] = dragPos[d.id] ?? (s ? { x: Math.round(s.x), y: Math.round(s.y) } : auto) ?? ZERO
    }
    return positions
  }, [devices, savedMap, dragPos])

  const centres = useMemo(() => {
    const out: Record<number, { x: number; y: number }> = {}
    for (const d of devices) {
      const p = resolved[d.id] ?? ZERO
      out[d.id] = { x: p.x + NODE_W / 2, y: p.y + NODE_H / 2 }
    }
    return out
  }, [devices, resolved])

  const gateway = useMemo(() => devices.find((d) => d.is_gateway), [devices])

  const { nodes, edges } = useMemo(() => {
    const ns: Node<DeviceNodeData>[] = []
    const es: Edge<LanternEdgeData>[] = []
    for (const d of devices) {
      ns.push({
        id: String(d.id),
        type: 'device',
        position: resolved[d.id] ?? ZERO,
        draggable: !locked,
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
        const h = pickHandles(from, to)
        const others = devices
          .filter((o) => o.id !== d.id && o.id !== gateway.id)
          .map((o) => centres[o.id])
          .filter((p): p is { x: number; y: number } => Boolean(p))
        const curve = radialCurve(from, to, {
          fromSize: { w: NODE_W, h: NODE_H },
          toSize: { w: NODE_W, h: NODE_H },
          otherSize: { w: NODE_W, h: NODE_H },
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
            online: d.online,
            highlighted: related,
            dimmed: hoveredId != null && !related,
            curve,
          },
        })
      }
    }
    return { nodes: ns, edges: es }
  }, [devices, resolved, centres, gateway, locked, hoveredId, focusedId, pulseKeys])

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
      onDeviceContextMenu(e, d)
    },
    [devices, onFocus, onDeviceContextMenu, onPaneContextMenu],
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
    const layout = layoutDevices(devices, layoutMode)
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

  return (
    <div className="relative h-full w-full" data-topology-tab="board">
      {/* Ambient background glows */}
      <div className="pointer-events-none absolute inset-0 overflow-hidden">
        <div className="animate-float-slow absolute -top-32 left-1/4 h-[420px] w-[420px] rounded-full bg-cyan-500/10 blur-[110px]" />
        <div className="absolute top-1/3 -right-24 h-[380px] w-[380px] rounded-full bg-violet-600/10 blur-[120px]" />
      </div>

      {/* Board toolbar */}
      <div className="pointer-events-none absolute top-[58px] left-1/2 z-10 flex -translate-x-1/2 items-center gap-2">
        <div
          className="glass pointer-events-auto flex items-center gap-1 rounded-full p-1"
          data-testid="board-toolbar"
        >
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
            'glass pointer-events-auto flex items-center gap-1.5 rounded-full px-2.5 py-1.5 text-[11px]',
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
        className="relative z-[1]"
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

      {/* Hint */}
      <div className="pointer-events-none absolute right-4 bottom-4 z-10 hidden text-[11px] text-slate-500 md:block">
        拖动节点自由摆放（自动保存）· 双击节点重命名 · 右键打开操作菜单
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
          <div className="glass-strong w-full max-w-[380px] rounded-2xl p-5">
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
}: {
  active?: boolean
  onClick: () => void
  icon: React.ReactNode
  label: string
  title: string
  testId: string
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
      <span className="whitespace-nowrap">{label}</span>
    </button>
  )
}
