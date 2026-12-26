import { useEffect, useMemo, useRef, useState } from 'react'
import { AnimatePresence, motion } from 'framer-motion'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Bell, BellRing, CheckCheck, Inbox, Radio } from 'lucide-react'
import { markAllNotificationsRead, markNotificationRead } from '../api/client'
import type { NotificationItem } from '../api/types'
import { queryKeys, useNotificationsQuery } from '../hooks/queries'
import { relativeTime } from '../lib/deviceMeta'
import { useNav } from './NavContext'

const KIND_META: Record<string, { label: string; dot: string }> = {
  info: { label: '通知', dot: 'bg-sky-400' },
  new_device: { label: '新设备', dot: 'bg-emerald-400' },
  public_ip: { label: '公网 IP', dot: 'bg-amber-400' },
  upnp: { label: 'UPnP', dot: 'bg-violet-400' },
  system: { label: '系统', dot: 'bg-cyan-400' },
}

function kindMeta(kind: string) {
  return KIND_META[kind] ?? KIND_META.info
}

interface NotificationBellProps {
  /** Unread count coming from SSE bumps, merged with query data. */
  liveUnread?: number | null
  /** Notifications pushed via SSE that may not be in the query cache yet. */
  liveItems?: NotificationItem[]
}

export function NotificationBell({ liveUnread = null, liveItems = [] }: NotificationBellProps) {
  const [open, setOpen] = useState(false)
  const panelRef = useRef<HTMLDivElement>(null)
  const { data, isError } = useNotificationsQuery()
  const queryClient = useQueryClient()
  const nav = useNav()

  const items = useMemo(() => {
    const byId = new Map<number, NotificationItem>()
    for (const n of data?.notifications ?? []) byId.set(n.id, n)
    for (const n of liveItems) if (!byId.has(n.id)) byId.set(n.id, n)
    return [...byId.values()]
  }, [data, liveItems])
  const unread = Math.max(data?.unread ?? 0, liveUnread ?? 0, items.filter((n) => !n.read_at).length)

  const readOne = useMutation({
    mutationFn: (id: number) => markNotificationRead(id),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: queryKeys.notifications }),
  })
  const readAll = useMutation({
    mutationFn: () => markAllNotificationsRead(),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: queryKeys.notifications }),
  })

  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      if (panelRef.current && !panelRef.current.contains(e.target as Node)) setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && setOpen(false)
    window.addEventListener('mousedown', onDown, true)
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('mousedown', onDown, true)
      window.removeEventListener('keydown', onKey)
    }
  }, [open])

  const sorted = useMemo(() => [...items].sort((a, b) => b.created_at - a.created_at), [items])

  const handleOpenItem = (item: NotificationItem) => {
    if (!item.read_at) readOne.mutate(item.id)
    if (item.device_id != null) {
      setOpen(false)
      nav.openDevice({ view: 'topology', deviceId: item.device_id })
    }
  }

  return (
    <div className="relative" ref={panelRef}>
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className={[
          'relative flex h-10 w-10 items-center justify-center rounded-xl border transition-all md:h-9 md:w-9',
          open
            ? 'border-cyan-300/45 bg-cyan-400/15 text-cyan-100 glow-border-cyan'
            : 'border-white/10 bg-white/[0.04] text-slate-300 hover:border-white/20 hover:bg-white/[0.08] hover:text-slate-50',
        ].join(' ')}
        aria-label={`通知中心（${unread} 条未读）`}
        aria-expanded={open}
        title="通知中心"
      >
        {unread > 0 ? <BellRing size={17} /> : <Bell size={17} />}
        {unread > 0 && (
          <motion.span
            key={unread}
            initial={{ scale: 0.5, opacity: 0 }}
            animate={{ scale: 1, opacity: 1 }}
            className="absolute -top-1.5 -right-1.5 flex h-[18px] min-w-[18px] items-center justify-center rounded-full bg-gradient-to-br from-cyan-400 to-blue-500 px-1 text-[10px] font-bold text-slate-950 shadow-[0_0_12px_rgba(34,211,238,0.7)]"
          >
            {unread > 99 ? '99+' : unread}
          </motion.span>
        )}
      </button>

      <AnimatePresence>
        {open && (
          <motion.div
            initial={{ opacity: 0, y: -8, scale: 0.97 }}
            animate={{ opacity: 1, y: 0, scale: 1 }}
            exit={{ opacity: 0, y: -6, scale: 0.98 }}
            transition={{ duration: 0.15, ease: 'easeOut' }}
            className="glass-strong fixed top-[62px] right-2 left-2 z-50 mt-0 max-h-[calc(100dvh-74px)] overflow-hidden rounded-2xl sm:absolute sm:top-auto sm:right-0 sm:left-auto sm:mt-2.5 sm:w-[min(92vw,400px)]"
            role="dialog"
            aria-label="通知列表"
          >
            <div className="flex items-center justify-between border-b border-white/8 px-4 py-3">
              <div>
                <div className="text-[13.5px] font-semibold text-slate-100">通知中心</div>
                <div className="text-[11px] text-slate-500">
                  {isError ? '后端不可达 · 仅显示已有数据' : unread > 0 ? `${unread} 条未读` : '全部已读'}
                </div>
              </div>
              <button
                type="button"
                disabled={unread === 0 || readAll.isPending}
                onClick={() => readAll.mutate()}
                className="flex min-h-9 items-center gap-1 rounded-lg px-2 py-1 text-[11.5px] text-cyan-300 transition-colors hover:bg-cyan-400/10 disabled:cursor-not-allowed disabled:text-slate-600"
              >
                <CheckCheck size={13} />
                全部已读
              </button>
            </div>

            <div className="max-h-[min(62vh,440px)] overflow-y-auto overscroll-contain">
              {sorted.length === 0 ? (
                <div className="flex flex-col items-center gap-2 px-4 py-10 text-slate-500">
                  <Inbox size={26} strokeWidth={1.5} />
                  <div className="text-[12px]">暂无通知</div>
                  <div className="text-[10.5px] text-slate-600">
                    新设备接入、公网 IP 变化等事件会出现在这里
                  </div>
                </div>
              ) : (
                sorted.map((n) => (
                  <NotificationRow
                    key={n.id}
                    item={n}
                    onOpen={() => handleOpenItem(n)}
                    onRead={() => readOne.mutate(n.id)}
                  />
                ))
              )}
            </div>
          </motion.div>
        )}
      </AnimatePresence>
    </div>
  )
}

function NotificationRow({
  item,
  onOpen,
  onRead,
}: {
  item: NotificationItem
  onOpen: () => void
  onRead: () => void
}) {
  const meta = kindMeta(item.kind)
  const unread = !item.read_at
  const clickable = item.device_id != null
  return (
    <div
      role="button"
      tabIndex={0}
      onClick={onOpen}
      onKeyDown={(e) => {
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault()
          onOpen()
        }
      }}
      className={[
        'flex w-full cursor-pointer items-start gap-3 border-b border-white/5 px-4 py-3 text-left transition-colors last:border-b-0 focus:outline-none focus-visible:bg-cyan-400/10',
        unread ? 'bg-cyan-400/[0.045] hover:bg-cyan-400/[0.09]' : 'hover:bg-white/[0.04]',
      ].join(' ')}
      title={clickable ? '点击查看设备' : '点击标记为已读'}
    >
      <span className={`mt-1.5 h-2 w-2 shrink-0 rounded-full ${meta.dot} ${unread ? 'shadow-[0_0_8px_currentColor]' : 'opacity-40'}`} />
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-2">
          <span className="truncate text-[12.5px] font-medium text-slate-100">{item.title}</span>
          <span className="shrink-0 rounded bg-white/5 px-1.5 py-px text-[9.5px] text-slate-400">{meta.label}</span>
          {unread && <span className="ml-auto shrink-0 text-[9.5px] font-medium text-cyan-300">未读</span>}
        </div>
        {item.body && <div className="mt-0.5 text-[11.5px] leading-relaxed text-slate-400">{item.body}</div>}
        <div className="mt-1 flex items-center gap-2">
          <span className="font-mono text-[10px] text-slate-600">{relativeTime(item.created_at)}</span>
          {clickable && (
            <span className="inline-flex items-center gap-0.5 text-[10px] text-cyan-400/80">
              <Radio size={9} /> 查看设备
            </span>
          )}
        </div>
      </div>
      {unread && (
        <button
          type="button"
          aria-label="标记为已读"
          title="标记为已读"
          onClick={(e) => {
            e.stopPropagation()
            onRead()
          }}
          className="mt-0.5 flex h-9 w-9 shrink-0 items-center justify-center rounded-md text-slate-500 hover:bg-white/10 hover:text-cyan-200 md:h-auto md:w-auto md:p-1"
        >
          <CheckCheck size={12} />
        </button>
      )}
    </div>
  )
}
