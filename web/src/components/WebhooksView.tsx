import { useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { AnimatePresence, motion } from 'framer-motion'
import {
  AlertTriangle,
  BellRing,
  CheckCircle2,
  ChevronDown,
  Clock,
  Copy,
  Info,
  LoaderCircle,
  Pencil,
  Plus,
  Power,
  RefreshCw,
  Send,
  Trash2,
  Webhook as WebhookIcon,
  X,
  XCircle,
} from 'lucide-react'
import { ApiError, createWebhook, deleteWebhook, testWebhook, updateWebhook } from '../api/client'
import type { Webhook, WebhookInput, WebhookTestResult } from '../api/types'
import { queryKeys, useWebhookDeliveriesQuery, useWebhookEventsQuery, useWebhooksQuery } from '../hooks/queries'
import { formatDateTime, relativeTime } from '../lib/deviceMeta'
import { p3ErrMsg, p3ErrorText, isP3NotReady, isP3Unavailable } from '../lib/p3Error'
import {
  DEFAULT_WEBHOOK_EVENTS,
  WEBHOOK_EVENT_CATEGORIES,
  webhookCategoryLabel,
  webhookEventCategory,
  webhookEventLabel,
  type WebhookEventDef,
} from '../lib/p3Meta'
import { useToast } from './Toast'

interface FormState {
  id: number | null
  name: string
  url: string
  secret: string
  clearSecret: boolean
  hasSecret: boolean
  events: Set<string>
  enabled: boolean
}

function emptyForm(): FormState {
  return { id: null, name: '', url: '', secret: '', clearSecret: false, hasSecret: false, events: new Set(), enabled: true }
}

function formFromWebhook(w: Webhook): FormState {
  return {
    id: w.id,
    name: w.name ?? '',
    url: w.url ?? '',
    secret: '',
    clearSecret: false,
    hasSecret: Boolean(w.has_secret),
    events: new Set(Array.isArray(w.events) ? w.events : []),
    enabled: w.enabled !== false,
  }
}

export function WebhooksView() {
  const toast = useToast()
  const queryClient = useQueryClient()
  const query = useWebhooksQuery()
  const eventsQuery = useWebhookEventsQuery()
  const [form, setForm] = useState<FormState | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<Webhook | null>(null)
  const [testingId, setTestingId] = useState<number | null>(null)
  const [testResults, setTestResults] = useState<Record<number, WebhookTestResult>>({})
  const [togglingId, setTogglingId] = useState<number | null>(null)
  const [showHelp, setShowHelp] = useState(false)

  const webhooks = useMemo(() => query.data?.webhooks ?? [], [query.data])
  const available = query.data?.available !== false
  const notReady = query.isError && (isP3NotReady(query.error) || isP3Unavailable(query.error))

  // Event definitions: prefer backend list; fall back to built-in list.
  const eventDefs = useMemo<WebhookEventDef[]>(() => {
    const list = eventsQuery.data?.events ?? []
    if (list.length > 0) {
      return list.map((e) => ({
        event: e.event,
        description: e.description || webhookEventLabel(e.event),
        category: e.category || webhookEventCategory(e.event),
      }))
    }
    return DEFAULT_WEBHOOK_EVENTS
  }, [eventsQuery.data])

  const invalidate = () => {
    void queryClient.invalidateQueries({ queryKey: queryKeys.webhooks })
  }

  const toggleMutation = useMutation({
    mutationFn: ({ id, enabled }: { id: number; enabled: boolean }) => updateWebhook(id, { enabled }),
    onMutate: ({ id }) => setTogglingId(id),
    onSuccess: (_res, { enabled }) => {
      toast.push(enabled ? 'Webhook 已启用' : 'Webhook 已停用', 'success')
      invalidate()
    },
    onError: (err) => toast.push(p3ErrMsg(err, '切换启用状态失败'), 'warn'),
    onSettled: () => setTogglingId(null),
  })

  const testMutation = useMutation({
    mutationFn: (id: number) => testWebhook(id),
    onMutate: (id) => setTestingId(id),
    onSuccess: (res, id) => {
      setTestResults((prev) => ({ ...prev, [id]: res }))
      if (res.ok) {
        toast.push(`测试投递成功${res.status ? `（HTTP ${res.status}）` : ''}${res.duration_ms != null ? ` · ${Math.round(res.duration_ms)} ms` : ''}`, 'success')
      } else {
        toast.push(`测试投递失败：${res.error || (res.status ? `HTTP ${res.status}` : '无响应')}`, 'warn')
      }
      invalidate()
    },
    onError: (err, id) => {
      const res: WebhookTestResult = {
        ok: false,
        status: err instanceof ApiError ? err.status : null,
        error: p3ErrMsg(err, '测试失败'),
      }
      setTestResults((prev) => ({ ...prev, [id]: res }))
      toast.push(`测试投递失败：${res.error}`, 'warn')
    },
    onSettled: () => setTestingId(null),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => deleteWebhook(id),
    onSuccess: (_res, id) => {
      setDeleteTarget(null)
      setTestResults((prev) => {
        const next = { ...prev }
        delete next[id]
        return next
      })
      toast.push('Webhook 已删除', 'success')
      invalidate()
    },
    onError: (err) => toast.push(p3ErrMsg(err, '删除 Webhook 失败'), 'warn'),
  })

  return (
    <div className="flex h-full min-h-0 flex-col gap-3" data-testid="webhooks-view">
      {/* Header */}
      <div className="glass flex shrink-0 flex-wrap items-center gap-3 rounded-2xl px-4 py-3">
        <div className="flex min-w-0 items-center gap-2.5">
          <span className="flex h-9 w-9 items-center justify-center rounded-xl border border-violet-300/25 bg-violet-400/10 text-violet-200">
            <WebhookIcon size={17} />
          </span>
          <div className="min-w-0">
            <div className="text-[14px] font-semibold text-slate-100">Webhook</div>
            <div className="truncate text-[11px] text-slate-500">
              将 LANtern 事件推送到 Home Assistant / 自定义脚本
            </div>
          </div>
        </div>
        <div className="ml-auto flex items-center gap-2">
          <button
            type="button"
            onClick={() => setShowHelp((v) => !v)}
            aria-expanded={showHelp}
            className="rounded-lg border border-white/8 bg-white/[0.03] p-1.5 text-slate-400 hover:border-cyan-300/35 hover:text-cyan-200"
            title="查看推送格式示例"
            aria-label="查看推送格式示例"
          >
            <Info size={13} />
          </button>
          <button
            type="button"
            onClick={() => void query.refetch()}
            disabled={query.isFetching}
            aria-label="刷新 Webhook"
            title="刷新 Webhook"
            className="rounded-lg border border-white/8 bg-white/[0.03] p-1.5 text-slate-400 hover:border-violet-300/35 hover:text-violet-200 disabled:opacity-50"
          >
            <RefreshCw size={13} className={query.isFetching ? 'animate-spin' : ''} />
          </button>
          <button
            type="button"
            onClick={() => setForm(emptyForm())}
            data-testid="webhook-new"
            className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-violet-400 to-fuchsia-500 px-3 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90"
          >
            <Plus size={13} /> 新建 Webhook
          </button>
        </div>
      </div>

      {/* Payload example help */}
      <AnimatePresence initial={false}>
        {showHelp && (
          <motion.div
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: 'auto', opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            className="overflow-hidden"
          >
            <div className="glass rounded-2xl px-4 py-3 text-[11.5px] leading-relaxed text-slate-400" data-testid="webhook-help">
              <div className="mb-1.5 font-semibold text-slate-200">推送格式（POST application/json）</div>
              <pre className="overflow-x-auto rounded-xl border border-white/8 bg-ink-950/70 px-3 py-2 font-mono text-[10.5px] leading-relaxed text-slate-300">{`{
  "event": "device.online",
  "at": 1798216207,
  "data": { "id": 12, "name": "Windows Desktop", "ip": "192.168.1.18" }
}`}</pre>
              <div className="mt-1.5">
                若配置了 Secret，请求头会附带 <span className="font-mono text-slate-200">X-LANtern-Signature</span>（HMAC-SHA256）。Home Assistant 可在自动化中使用 Webhook 触发器
                <span className="font-mono text-slate-300"> http://192.168.1.18:8123/api/webhook/&lt;id&gt;</span> 接收。
              </div>
            </div>
          </motion.div>
        )}
      </AnimatePresence>

      {/* Body */}
      <div className="min-h-0 flex-1 overflow-y-auto pr-0.5">
        {query.isLoading ? (
          <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
            {Array.from({ length: 2 }).map((_, i) => (
              <div key={i} className="glass h-[180px] animate-pulse rounded-2xl opacity-60" />
            ))}
          </div>
        ) : notReady ? (
          <div className="flex h-full items-center justify-center p-6" data-testid="webhooks-not-ready">
            <div className="glass flex max-w-[460px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
              <div className="flex h-12 w-12 items-center justify-center rounded-full border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
                <Info size={22} />
              </div>
              <div className="text-[14px] font-semibold text-slate-100">Phase 3 后端尚未就绪</div>
              <div className="text-[12px] leading-relaxed text-slate-400">{p3ErrorText(query.error)}</div>
              <button
                type="button"
                onClick={() => void query.refetch()}
                className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-1.5 text-[12px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
              >
                <RefreshCw size={13} /> 重试
              </button>
            </div>
          </div>
        ) : query.isError ? (
          <div className="flex h-full items-center justify-center p-6" data-testid="webhooks-error">
            <div className="glass flex max-w-[460px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
              <div className="flex h-12 w-12 items-center justify-center rounded-full border border-rose-300/30 bg-rose-400/10 text-rose-200">
                <AlertTriangle size={22} />
              </div>
              <div className="text-[14px] font-semibold text-slate-100">读取 Webhook 列表失败</div>
              <div className="text-[12px] leading-relaxed text-slate-400">{p3ErrorText(query.error)}</div>
              <button
                type="button"
                onClick={() => void query.refetch()}
                className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-1.5 text-[12px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
              >
                <RefreshCw size={13} /> 重试
              </button>
            </div>
          </div>
        ) : !available ? (
          <div className="flex h-full items-center justify-center p-6" data-testid="webhooks-unavailable">
            <div className="glass flex max-w-[460px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
              <div className="flex h-12 w-12 items-center justify-center rounded-full border border-slate-300/25 bg-slate-400/10 text-slate-300">
                <WebhookIcon size={22} />
              </div>
              <div className="text-[14px] font-semibold text-slate-100">Webhook 当前不可用</div>
              <div className="text-[12px] leading-relaxed text-slate-400">
                {query.data?.reason || '后端 Webhook 子系统未启用（可在配置中开启后重启）。'}
              </div>
            </div>
          </div>
        ) : webhooks.length === 0 ? (
          <div className="flex h-full items-center justify-center p-6" data-testid="webhooks-empty">
            <div className="glass flex max-w-[520px] flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center">
              <div className="flex h-12 w-12 items-center justify-center rounded-full border border-violet-300/25 bg-violet-400/10 text-violet-200">
                <BellRing size={22} />
              </div>
              <div className="text-[14px] font-semibold text-slate-100">尚未配置 Webhook</div>
              <div className="text-[12px] leading-relaxed text-slate-400">
                把 LANtern 事件推送到 Home Assistant 或自定义脚本：设备上线/离线、新设备发现、公网 IP 变化、UPnP 映射、安全告警与网关不可达等。
              </div>
              <pre className="mt-1 w-full overflow-x-auto rounded-xl border border-white/8 bg-ink-950/70 px-3 py-2 text-left font-mono text-[10.5px] leading-relaxed text-slate-400">{`POST <你的 URL>  Content-Type: application/json
{ "event": "device.online", "at": 1798216207,
  "data": { "id": 12, "name": "Windows Desktop", "ip": "192.168.1.18" } }`}</pre>
              <button
                type="button"
                onClick={() => setForm(emptyForm())}
                data-testid="webhook-empty-new"
                className="mt-1 flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-violet-400 to-fuchsia-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 hover:opacity-90"
              >
                <Plus size={14} /> 新建 Webhook
              </button>
            </div>
          </div>
        ) : (
          <motion.div layout className="grid grid-cols-1 gap-3 lg:grid-cols-2" data-testid="webhooks-grid">
            <AnimatePresence initial={false}>
              {webhooks.map((w) => (
                <WebhookCard
                  key={w.id}
                  w={w}
                  eventDefs={eventDefs}
                  testing={testingId === w.id}
                  toggling={togglingId === w.id}
                  testResult={testResults[w.id]}
                  onTest={() => testMutation.mutate(w.id)}
                  onToggle={(enabled) => toggleMutation.mutate({ id: w.id, enabled })}
                  onEdit={() => setForm(formFromWebhook(w))}
                  onDelete={() => setDeleteTarget(w)}
                />
              ))}
            </AnimatePresence>
          </motion.div>
        )}
      </div>

      <AnimatePresence>
        {form && (
          <WebhookFormModal
            key={form.id ?? 'new'}
            initial={form}
            eventDefs={eventDefs}
            onClose={() => setForm(null)}
            onSaved={() => {
              setForm(null)
              invalidate()
            }}
          />
        )}
      </AnimatePresence>

      <AnimatePresence>
        {deleteTarget && (
          <motion.div
            initial={{ opacity: 0 }}
            animate={{ opacity: 1 }}
            exit={{ opacity: 0 }}
            className="fixed inset-0 z-[900] flex items-center justify-center bg-black/60 p-4 backdrop-blur-sm"
            onMouseDown={(e) => {
              if (e.target === e.currentTarget && !deleteMutation.isPending) setDeleteTarget(null)
            }}
            role="dialog"
            aria-modal="true"
            aria-label="删除 Webhook"
            data-testid="webhook-delete-dialog"
          >
            <motion.div
              initial={{ scale: 0.96, y: 8 }}
              animate={{ scale: 1, y: 0 }}
              className="glass-strong max-h-[calc(100dvh-1rem)] w-full max-w-[min(420px,calc(100vw-1rem))] overflow-y-auto rounded-2xl p-5"
            >
              <div className="mb-2 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
                <AlertTriangle size={16} className="text-rose-300" /> 删除 Webhook
              </div>
              <div className="mb-4 text-[12.5px] leading-relaxed text-slate-300">
                确定删除「{deleteTarget.name}」？删除后不再向{' '}
                <span className="font-mono text-slate-200">{deleteTarget.url}</span> 推送事件。
              </div>
              <div className="flex justify-end gap-2">
                <button
                  type="button"
                  onClick={() => setDeleteTarget(null)}
                  disabled={deleteMutation.isPending}
                  className="rounded-xl px-3.5 py-2 text-[12.5px] text-slate-400 hover:bg-white/[0.06] hover:text-slate-200"
                >
                  取消
                </button>
                <button
                  type="button"
                  onClick={() => deleteMutation.mutate(deleteTarget.id)}
                  disabled={deleteMutation.isPending}
                  data-testid="webhook-delete-confirm"
                  className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-rose-400 to-red-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-50"
                >
                  {deleteMutation.isPending && <LoaderCircle size={13} className="animate-spin" />}
                  {deleteMutation.isPending ? '删除中…' : '确认删除'}
                </button>
              </div>
            </motion.div>
          </motion.div>
        )}
      </AnimatePresence>
    </div>
  )
}

// ---------------------------------------------------------------------------
// Webhook card
// ---------------------------------------------------------------------------

function statusMeta(w: Webhook): { label: string; color: string; ok: boolean } | null {
  // Backend uses 0/""/0 for "never delivered".
  const status = w.last_status ?? 0
  const deliveredAt = w.last_delivery_at ?? 0
  const failCount = w.fail_count ?? 0
  if (status === 0 && deliveredAt === 0 && !w.last_error && failCount === 0) return null
  if (status === 0) {
    return { label: w.last_error ? '连接失败' : '投递失败', color: '#fb7185', ok: false }
  }
  const ok = status >= 200 && status < 300
  return { label: `HTTP ${status}`, color: ok ? '#34d399' : '#fb7185', ok: !ok ? false : !w.last_error }
}

function WebhookCard({
  w,
  eventDefs,
  testing,
  toggling,
  testResult,
  onTest,
  onToggle,
  onEdit,
  onDelete,
}: {
  w: Webhook
  eventDefs: WebhookEventDef[]
  testing: boolean
  toggling: boolean
  testResult?: WebhookTestResult
  onTest: () => void
  onToggle: (enabled: boolean) => void
  onEdit: () => void
  onDelete: () => void
}) {
  const toast = useToast()
  const [showDeliveries, setShowDeliveries] = useState(false)
  const deliveriesQuery = useWebhookDeliveriesQuery(showDeliveries ? w.id : null)
  const deliveries = deliveriesQuery.data?.deliveries ?? []
  const deliveriesUnsupported =
    deliveriesQuery.isError &&
    (isP3NotReady(deliveriesQuery.error) || isP3Unavailable(deliveriesQuery.error))
  const st = statusMeta(w)
  const events = w.events ?? []
  // Backend treats [] and ["*"] both as "all events".
  const allEvents = events.length === 0 || events.includes('*')
  const failCount = w.fail_count ?? 0
  const copyUrl = async () => {
    try {
      await navigator.clipboard.writeText(w.url)
      toast.push('已复制 Webhook URL', 'success')
    } catch {
      toast.push(w.url, 'warn')
    }
  }
  return (
    <motion.article
      layout
      initial={{ opacity: 0, y: 8 }}
      animate={{ opacity: 1, y: 0 }}
      exit={{ opacity: 0, scale: 0.97 }}
      transition={{ duration: 0.16 }}
      data-testid="webhook-card"
      data-webhook-id={w.id}
      data-enabled={w.enabled ? 'true' : 'false'}
      className={[
        'glass flex flex-col gap-2.5 rounded-2xl p-3.5 transition-colors',
        w.enabled ? 'hover:border-violet-300/25' : 'opacity-75',
      ].join(' ')}
    >
      <div className="flex items-start gap-2.5">
        <span
          className={[
            'flex h-9 w-9 shrink-0 items-center justify-center rounded-xl border',
            w.enabled
              ? 'border-violet-300/30 bg-violet-400/12 text-violet-200'
              : 'border-white/10 bg-white/[0.04] text-slate-500',
          ].join(' ')}
        >
          <WebhookIcon size={16} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            <span className="truncate text-[13px] font-semibold text-slate-100" title={w.name} data-testid="webhook-name">
              {w.name || `Webhook #${w.id}`}
            </span>
            {w.has_secret && (
              <span
                className="shrink-0 rounded bg-emerald-400/12 px-1.5 py-px text-[9.5px] text-emerald-200"
                title="已配置签名 Secret（X-LANtern-Signature）"
              >
                已签名
              </span>
            )}
            {!w.enabled && <span className="shrink-0 rounded bg-slate-400/15 px-1.5 py-px text-[9.5px] text-slate-300">已停用</span>}
          </div>
          <div className="mt-0.5 flex items-center gap-1">
            <span className="truncate font-mono text-[10.5px] text-slate-400" title={w.url}>
              {w.url}
            </span>
            <button
              type="button"
              onClick={() => void copyUrl()}
              aria-label="复制 URL"
              title="复制 URL"
              className="shrink-0 rounded p-1 text-slate-600 hover:bg-white/[0.06] hover:text-slate-200"
            >
              <Copy size={10} />
            </button>
          </div>
        </div>
        {/* enable switch */}
        <button
          type="button"
          role="switch"
          aria-checked={w.enabled}
          aria-label={w.enabled ? '停用 Webhook' : '启用 Webhook'}
          onClick={() => onToggle(!w.enabled)}
          disabled={toggling}
          data-testid="webhook-toggle"
          className={[
            'relative h-[22px] w-[40px] shrink-0 rounded-full border transition-colors disabled:opacity-50',
            w.enabled ? 'border-violet-300/40 bg-violet-400/35' : 'border-white/12 bg-white/[0.06]',
          ].join(' ')}
        >
          <span
            className={[
              'absolute top-1/2 flex h-[16px] w-[16px] -translate-y-1/2 items-center justify-center rounded-full transition-all',
              w.enabled ? 'left-[20px] bg-violet-200 text-violet-900' : 'left-[2px] bg-slate-400 text-slate-800',
            ].join(' ')}
          >
            {toggling ? <LoaderCircle size={10} className="animate-spin" /> : <Power size={10} />}
          </span>
        </button>
      </div>

      {/* Events */}
      <div className="flex flex-wrap gap-1" data-testid="webhook-events">
        {events.length === 0 ? (
          <span className="text-[10.5px] text-slate-600">未订阅事件</span>
        ) : allEvents ? (
          <span className="rounded-full border border-violet-300/30 bg-violet-400/12 px-2 py-0.5 text-[10px] text-violet-100">
            全部事件 (*)
          </span>
        ) : (
          <>
            {events.slice(0, 5).map((ev) => (
              <span
                key={ev}
                className="rounded-full bg-white/[0.05] px-2 py-0.5 font-mono text-[10px] text-slate-300"
                title={ev}
              >
                {ev}
              </span>
            ))}
            {events.length > 5 && (
              <span
                className="rounded-full bg-white/[0.05] px-2 py-0.5 text-[10px] text-slate-400"
                title={events.slice(5).map((ev) => `${ev}（${webhookEventLabel(ev, eventDefs)}）`).join('\n')}
              >
                +{events.length - 5}
              </span>
            )}
          </>
        )}
      </div>

      {/* Delivery status */}
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-xl border border-white/6 bg-white/[0.02] px-2.5 py-1.5 text-[10.5px]" data-testid="webhook-status">
        {st ? (
          <>
            <span className="flex items-center gap-1" style={{ color: st.color }}>
              {st.ok ? <CheckCircle2 size={12} /> : <XCircle size={12} />}
              <span className="font-mono">{st.label}</span>
            </span>
            {(w.last_delivery_at ?? 0) > 0 && (
              <span className="flex items-center gap-1 text-slate-500" title={formatDateTime(w.last_delivery_at)}>
                <Clock size={10} /> {relativeTime(w.last_delivery_at)}
              </span>
            )}
            {failCount > 0 && (
              <span className="flex items-center gap-1 text-amber-300" title="连续/累计失败次数">
                <AlertTriangle size={10} /> 失败 {failCount} 次
              </span>
            )}
          </>
        ) : (
          <span className="text-slate-500">尚未投递</span>
        )}
        {w.last_error && (
          <span className="min-w-0 flex-1 truncate text-rose-300/85" title={w.last_error} data-testid="webhook-last-error">
            {w.last_error}
          </span>
        )}
      </div>

      {/* Latest test result */}
      {testResult && (
        <div
          className={[
            'rounded-xl border px-2.5 py-1.5 text-[10.5px] leading-relaxed',
            testResult.ok
              ? 'border-emerald-300/25 bg-emerald-400/[0.06] text-emerald-100'
              : 'border-rose-400/30 bg-rose-500/10 text-rose-200',
          ].join(' ')}
          data-testid="webhook-test-result"
          data-ok={testResult.ok ? 'true' : 'false'}
        >
          <div className="flex flex-wrap items-center gap-x-2">
            {testResult.ok ? <CheckCircle2 size={12} /> : <XCircle size={12} />}
            <span className="font-medium">{testResult.ok ? '测试成功' : '测试失败'}</span>
            {testResult.status != null && (
              <span className="font-mono">{testResult.status > 0 ? `HTTP ${testResult.status}` : '连接失败'}</span>
            )}
            {testResult.duration_ms != null && <span className="font-mono">{Math.round(testResult.duration_ms)} ms</span>}
            {testResult.error && <span className="min-w-0 flex-1 truncate" title={testResult.error}>{testResult.error}</span>}
          </div>
        </div>
      )}

      {/* Recent deliveries (optional; GET /api/webhooks/{id}/deliveries) */}
      <div>
        <button
          type="button"
          onClick={() => setShowDeliveries((v) => !v)}
          aria-expanded={showDeliveries}
          data-testid="webhook-deliveries-toggle"
          className="flex items-center gap-1.5 text-[10.5px] text-slate-500 hover:text-violet-200"
        >
          <ChevronDown size={11} className={showDeliveries ? '' : '-rotate-90 transition-transform'} />
          最近投递明细
          {deliveriesQuery.data && <span className="font-mono text-slate-600">{deliveriesQuery.data.count} 条</span>}
        </button>
        <AnimatePresence initial={false}>
          {showDeliveries && (
            <motion.div
              initial={{ height: 0, opacity: 0 }}
              animate={{ height: 'auto', opacity: 1 }}
              exit={{ height: 0, opacity: 0 }}
              className="overflow-hidden"
            >
              <div className="mt-1.5 rounded-xl border border-white/6 bg-white/[0.02] px-2.5 py-2" data-testid="webhook-deliveries">
                {deliveriesQuery.isLoading ? (
                  <div className="flex items-center gap-1.5 text-[10.5px] text-slate-500">
                    <LoaderCircle size={11} className="animate-spin" /> 加载中…
                  </div>
                ) : deliveriesUnsupported ? (
                  <div className="text-[10.5px] text-slate-500">后端未提供投递明细接口（已跳过）。</div>
                ) : deliveriesQuery.isError ? (
                  <div className="text-[10.5px] text-rose-300/85">读取投递明细失败：{p3ErrorText(deliveriesQuery.error)}</div>
                ) : deliveries.length === 0 ? (
                  <div className="text-[10.5px] text-slate-500">尚无投递记录</div>
                ) : (
                  <ul className="flex flex-col gap-1">
                    {deliveries.map((d) => {
                      const ok = d.ok === true || ((d.status ?? 0) >= 200 && (d.status ?? 0) < 300)
                      return (
                        <li
                          key={d.id}
                          className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[10px] leading-relaxed"
                          data-testid="webhook-delivery-row"
                          data-ok={ok ? 'true' : 'false'}
                        >
                          <span className={ok ? 'text-emerald-300' : 'text-rose-300'}>
                            {ok ? <CheckCircle2 size={10} className="inline" /> : <XCircle size={10} className="inline" />}
                          </span>
                          <span className="font-mono text-slate-300">{d.status ? `HTTP ${d.status}` : '失败'}</span>
                          <span className="rounded bg-white/[0.05] px-1.5 py-px font-mono text-slate-400" title={d.event}>
                            {d.event || '—'}
                          </span>
                          {d.attempt != null && d.attempt > 1 && (
                            <span className="text-amber-300/85">第 {d.attempt} 次</span>
                          )}
                          {d.duration_ms != null && <span className="font-mono text-slate-500">{Math.round(d.duration_ms)} ms</span>}
                          <span className="text-slate-600" title={formatDateTime(d.created_at)}>
                            {d.created_at ? relativeTime(d.created_at) : '—'}
                          </span>
                          {d.error && (
                            <span className="min-w-0 flex-1 truncate text-rose-300/80" title={d.error}>
                              {d.error}
                            </span>
                          )}
                        </li>
                      )
                    })}
                  </ul>
                )}
              </div>
            </motion.div>
          )}
        </AnimatePresence>
      </div>

      {/* Actions */}
      <div className="mt-auto flex flex-wrap items-center gap-2 pt-0.5">
        <button
          type="button"
          onClick={onTest}
          disabled={testing}
          data-testid="webhook-test"
          className="flex items-center gap-1.5 rounded-xl border border-violet-300/30 bg-violet-400/12 px-3 py-1.5 text-[11.5px] font-medium text-violet-100 transition-colors hover:border-violet-300/55 hover:bg-violet-400/20 disabled:opacity-50"
        >
          {testing ? <LoaderCircle size={12} className="animate-spin" /> : <Send size={12} />}
          {testing ? '测试中…' : '测试'}
        </button>
        <button
          type="button"
          onClick={onEdit}
          data-testid="webhook-edit"
          className="flex items-center gap-1.5 rounded-xl border border-white/10 bg-white/[0.04] px-3 py-1.5 text-[11.5px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
        >
          <Pencil size={12} /> 编辑
        </button>
        <button
          type="button"
          onClick={onDelete}
          data-testid="webhook-delete"
          className="ml-auto flex items-center gap-1.5 rounded-xl px-2.5 py-1.5 text-[11.5px] text-slate-500 transition-colors hover:bg-rose-500/15 hover:text-rose-300"
        >
          <Trash2 size={12} /> 删除
        </button>
      </div>
    </motion.article>
  )
}

// ---------------------------------------------------------------------------
// Create / edit modal
// ---------------------------------------------------------------------------

function WebhookFormModal({
  initial,
  eventDefs,
  onClose,
  onSaved,
}: {
  initial: FormState
  eventDefs: WebhookEventDef[]
  onClose: () => void
  onSaved: () => void
}) {
  const toast = useToast()
  const queryClient = useQueryClient()
  const isEdit = initial.id != null
  const [name, setName] = useState(initial.name)
  const [url, setUrl] = useState(initial.url)
  const [secret, setSecret] = useState('')
  const [clearSecret, setClearSecret] = useState(false)
  const [enabled, setEnabled] = useState(initial.enabled)
  const [events, setEvents] = useState<Set<string>>(() => new Set(initial.events))
  const [error, setError] = useState<string | null>(null)
  const [showEvents, setShowEvents] = useState(true)
  const firstInput = useRef<HTMLInputElement>(null)

  useEffect(() => {
    firstInput.current?.focus()
  }, [])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  const grouped = useMemo(() => {
    const map = new Map<string, WebhookEventDef[]>()
    for (const d of eventDefs) {
      const cat = d.category || webhookEventCategory(d.event)
      const arr = map.get(cat) ?? []
      arr.push(d)
      map.set(cat, arr)
    }
    const order = [...WEBHOOK_EVENT_CATEGORIES] as string[]
    const keys = [...map.keys()].sort((a, b) => {
      const ia = order.indexOf(a)
      const ib = order.indexOf(b)
      return (ia === -1 ? 99 : ia) - (ib === -1 ? 99 : ib)
    })
    return keys.map((k) => ({ category: k, items: map.get(k) as WebhookEventDef[] }))
  }, [eventDefs])

  const wildcard = events.has('*')

  const toggleEvent = (ev: string) => {
    setError(null)
    setEvents((prev) => {
      const next = new Set(prev)
      if (ev === '*') {
        // Selecting "*" selects everything; clicking again clears all.
        if (next.has('*')) {
          next.clear()
        } else {
          next.clear()
          next.add('*')
        }
        return next
      }
      if (next.has('*')) next.delete('*')
      if (next.has(ev)) next.delete(ev)
      else next.add(ev)
      return next
    })
  }

  const saveMutation = useMutation({
    mutationFn: async (input: WebhookInput) => {
      if (isEdit && initial.id != null) return updateWebhook(initial.id, input)
      return createWebhook(input)
    },
    onSuccess: (w) => {
      void queryClient.invalidateQueries({ queryKey: queryKeys.webhooks })
      toast.push(isEdit ? `Webhook「${w.name || name}」已更新` : `Webhook「${w.name || name}」已创建`, 'success')
      onSaved()
    },
    onError: (err) => {
      if (err instanceof ApiError) {
        if (err.status === 404 || err.status === 501) setError('Phase 3 后端尚未就绪（404），无法保存 Webhook。')
        else if (err.status === 503) setError(`Webhook 服务暂不可用（503）：${err.message}`)
        else setError(err.message || `保存失败（HTTP ${err.status}）`)
      } else {
        setError(err instanceof Error ? err.message : '保存失败')
      }
    },
  })

  const submit = (e: React.FormEvent) => {
    e.preventDefault()
    const n = name.trim()
    const u = url.trim()
    if (!n) return setError('请填写名称')
    if (!/^https?:\/\//i.test(u)) return setError('URL 需以 http:// 或 https:// 开头')
    if (events.size === 0) return setError('请至少选择一个事件（可选择「全部事件 *」）')
    const input: WebhookInput = {
      name: n,
      url: u,
      events: [...events],
      enabled,
    }
    // Secret handling: on create include when non-empty; on edit omit when
    // left blank (keep existing), send "" only when the user chose to clear.
    if (!isEdit) {
      if (secret) input.secret = secret
    } else if (clearSecret) {
      input.secret = ''
    } else if (secret) {
      input.secret = secret
    }
    saveMutation.mutate(input)
  }

  const eventSelected = events.size

  return (
    <div
      className="fixed inset-0 z-[900] flex items-center justify-center bg-black/60 p-4 backdrop-blur-sm"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget && !saveMutation.isPending) onClose()
      }}
      role="dialog"
      aria-modal="true"
      aria-label={isEdit ? '编辑 Webhook' : '新建 Webhook'}
      data-testid="webhook-form-modal"
    >
      <motion.form
        initial={{ opacity: 0, scale: 0.96, y: 8 }}
        animate={{ opacity: 1, scale: 1, y: 0 }}
        onSubmit={submit}
        className="glass-strong flex max-h-[calc(100dvh-1rem)] w-full max-w-[min(560px,calc(100vw-1rem))] flex-col rounded-2xl"
      >
        <div className="flex items-center gap-2 border-b border-white/8 px-5 py-3.5">
          <WebhookIcon size={15} className="text-violet-300" />
          <div className="text-[14px] font-semibold text-slate-100">{isEdit ? '编辑 Webhook' : '新建 Webhook'}</div>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭"
            className="ml-auto rounded-lg p-1 text-slate-500 hover:bg-white/[0.06] hover:text-slate-200"
          >
            <X size={15} />
          </button>
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto px-5 py-3.5">
          <label className="mb-3 block">
            <span className="mb-1.5 block text-[11.5px] text-slate-400">名称</span>
            <input
              ref={firstInput}
              value={name}
              onChange={(e) => {
                setName(e.target.value)
                setError(null)
              }}
              placeholder="如 Home Assistant"
              data-testid="webhook-form-name"
              className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-3 py-2 text-[13px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-violet-300/50 focus:bg-white/[0.06]"
            />
          </label>

          <label className="mb-3 block">
            <span className="mb-1.5 block text-[11.5px] text-slate-400">URL</span>
            <input
              value={url}
              onChange={(e) => {
                setUrl(e.target.value)
                setError(null)
              }}
              placeholder="http://192.168.1.18:8123/api/webhook/lantern"
              data-testid="webhook-form-url"
              className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-3 py-2 font-mono text-[12.5px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-violet-300/50 focus:bg-white/[0.06]"
            />
            <span className="mt-1 block text-[10.5px] leading-relaxed text-slate-500">
              将向该 URL POST JSON。Home Assistant 可创建 Webhook 触发器（/api/webhook/&lt;id&gt;），或指向你自己的脚本。
            </span>
          </label>

          <div className="mb-3">
            <span className="mb-1.5 flex items-center gap-2 text-[11.5px] text-slate-400">
              签名 Secret（可选）
              {isEdit && initial.hasSecret && !clearSecret && (
                <span className="rounded bg-emerald-400/12 px-1.5 py-px text-[9.5px] text-emerald-200">已配置</span>
              )}
              {isEdit && clearSecret && (
                <span className="rounded bg-amber-400/15 px-1.5 py-px text-[9.5px] text-amber-200">保存后清除</span>
              )}
            </span>
            <div className="flex items-center gap-2">
              <input
                type="password"
                value={secret}
                onChange={(e) => {
                  setSecret(e.target.value)
                  if (e.target.value) setClearSecret(false)
                  setError(null)
                }}
                disabled={clearSecret}
                placeholder={isEdit ? (initial.hasSecret ? '留空表示不修改现有 Secret' : '未配置；输入以设置') : '用于 HMAC-SHA256 签名（可选）'}
                autoComplete="new-password"
                data-testid="webhook-form-secret"
                className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-3 py-2 text-[13px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-violet-300/50 focus:bg-white/[0.06] disabled:opacity-40"
              />
              {isEdit && initial.hasSecret && (
                <button
                  type="button"
                  onClick={() => {
                    setClearSecret((v) => !v)
                    setSecret('')
                    setError(null)
                  }}
                  data-testid="webhook-form-clear-secret"
                  className={[
                    'shrink-0 rounded-xl border px-2.5 py-2 text-[11.5px] transition-colors',
                    clearSecret
                      ? 'border-amber-300/45 bg-amber-400/15 text-amber-100'
                      : 'border-white/10 bg-white/[0.04] text-slate-400 hover:border-rose-300/40 hover:text-rose-200',
                  ].join(' ')}
                >
                  {clearSecret ? '取消清除' : '清除'}
                </button>
              )}
            </div>
            <span className="mt-1 block text-[10.5px] text-slate-500">
              配置后请求头附带 <span className="font-mono">X-LANtern-Signature</span>（HMAC-SHA256(body, secret)）。
            </span>
          </div>

          {/* Events multi-select grouped */}
          <div className="mb-3">
            <div className="mb-1.5 flex items-center justify-between">
              <button
                type="button"
                onClick={() => setShowEvents((v) => !v)}
                aria-expanded={showEvents}
                className="flex items-center gap-1.5 text-[11.5px] text-slate-400 hover:text-slate-200"
              >
                <ChevronDown size={12} className={showEvents ? '' : '-rotate-90 transition-transform'} />
                订阅事件
                <span className="rounded bg-white/[0.06] px-1.5 py-px font-mono text-[10px] text-slate-300" data-testid="webhook-form-event-count">
                  {wildcard ? '全部事件' : `${eventSelected} 个`}
                </span>
              </button>
              <button
                type="button"
                onClick={() => toggleEvent('*')}
                data-testid="webhook-form-select-all"
                className={[
                  'rounded-full border px-2.5 py-0.5 text-[10.5px] transition-colors',
                  wildcard
                    ? 'border-violet-300/45 bg-violet-400/20 text-violet-100'
                    : 'border-white/12 bg-white/[0.03] text-slate-400 hover:border-violet-300/40 hover:text-violet-100',
                ].join(' ')}
              >
                {wildcard ? '全部事件 *（已选）' : '全部事件 *'}
              </button>
            </div>
            {showEvents && (
              <div
                className="max-h-[240px] space-y-2.5 overflow-y-auto rounded-xl border border-white/8 bg-white/[0.02] p-2.5"
                data-testid="webhook-form-events"
              >
                {grouped.map(({ category, items }) => (
                  <div key={category}>
                    <div className="mb-1 text-[10px] font-semibold tracking-wide text-slate-500 uppercase">{webhookCategoryLabel(category)}</div>
                    <div className="grid grid-cols-1 gap-1 sm:grid-cols-2">
                      {items.map((d) => {
                        const on = wildcard || events.has(d.event)
                        const lockedByWildcard = wildcard && d.event !== '*'
                        return (
                          <label
                            key={d.event}
                            className={[
                              'flex cursor-pointer items-center gap-2 rounded-lg border px-2 py-1.5 transition-colors',
                              on ? 'border-violet-300/30 bg-violet-400/[0.08]' : 'border-white/5 bg-white/[0.015] hover:bg-white/[0.04]',
                              lockedByWildcard ? 'cursor-default opacity-70' : '',
                            ].join(' ')}
                            title={d.description || d.event}
                            data-testid="webhook-event-option"
                            data-event={d.event}
                          >
                            <input
                              type="checkbox"
                              checked={on}
                              disabled={lockedByWildcard}
                              onChange={() => toggleEvent(d.event)}
                              className="h-3.5 w-3.5 accent-violet-400"
                            />
                            <span className="min-w-0 flex-1">
                              <span className="block truncate font-mono text-[10.5px] text-slate-200">{d.event}</span>
                              {d.description && <span className="block truncate text-[9.5px] text-slate-500">{d.description}</span>}
                            </span>
                          </label>
                        )
                      })}
                    </div>
                  </div>
                ))}
              </div>
            )}
            {events.size === 0 && (
              <span className="mt-1 block text-[10.5px] text-amber-300/85">至少选择一个事件；可点击「全部事件 *」接收所有事件。</span>
            )}
          </div>

          <label className="flex cursor-pointer items-center gap-2.5 rounded-xl border border-white/8 bg-white/[0.02] px-3 py-2">
            <input
              type="checkbox"
              checked={enabled}
              onChange={(e) => setEnabled(e.target.checked)}
              data-testid="webhook-form-enabled"
              className="h-3.5 w-3.5 accent-violet-400"
            />
            <span className="text-[12px] text-slate-200">启用（保存后立即开始推送）</span>
          </label>
        </div>

        {error && (
          <div
            className="mx-5 mb-2 flex items-start gap-2 rounded-xl border border-rose-400/35 bg-rose-500/12 px-3 py-2 text-[11.5px] leading-relaxed text-rose-200"
            data-testid="webhook-form-error"
            role="alert"
          >
            <AlertTriangle size={13} className="mt-0.5 shrink-0" />
            <span>{error}</span>
          </div>
        )}

        <div className="flex items-center justify-end gap-2 border-t border-white/8 px-5 py-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded-xl px-3.5 py-2 text-[12.5px] text-slate-400 hover:bg-white/[0.06] hover:text-slate-200"
          >
            取消
          </button>
          <button
            type="submit"
            disabled={saveMutation.isPending}
            data-testid="webhook-form-save"
            className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-violet-400 to-fuchsia-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 hover:opacity-90 disabled:opacity-50"
          >
            {saveMutation.isPending && <LoaderCircle size={13} className="animate-spin" />}
            {saveMutation.isPending ? '保存中…' : isEdit ? '保存修改' : '创建 Webhook'}
          </button>
        </div>
      </motion.form>
    </div>
  )
}
