import {
  ArrowDownToLine,
  ArrowRight,
  ArrowUpFromLine,
  CircleCheck,
  CircleX,
  Ban,
  Loader2,
  Trash2,
  X,
} from 'lucide-react'
import { formatBytes, type SshTransfer } from '../../api/ssh'

interface TransfersBarProps {
  transfers: SshTransfer[]
  onCancel: (id: number) => void
  onClear: (id: number) => void
}

const STATUS_META: Record<string, { label: string; cls: string }> = {
  running: { label: '进行中', cls: 'text-cyan-200' },
  done: { label: '完成', cls: 'text-emerald-300' },
  failed: { label: '失败', cls: 'text-rose-300' },
  canceled: { label: '已取消', cls: 'text-slate-400' },
}

function directionMeta(t: SshTransfer) {
  if (t.direction === 'upload') return { icon: ArrowUpFromLine, label: '上传' }
  if (t.direction === 'download') return { icon: ArrowDownToLine, label: '下载' }
  if (t.direction === 'move') return { icon: ArrowRight, label: '移动' }
  return { icon: ArrowRight, label: '复制' }
}

/** Persistent device ↔ device transfer list shown inside the Files tab. */
export function TransfersBar({ transfers, onCancel, onClear }: TransfersBarProps) {
  if (transfers.length === 0) return null
  return (
    <div className="glass shrink-0 rounded-2xl p-3" data-testid="transfers-bar">
      <div className="mb-2 flex items-center gap-2 text-[12px] font-semibold text-slate-200">
        <ArrowRight size={13} className="text-cyan-300" />
        设备间传输
        <span className="rounded-full bg-white/5 px-1.5 py-px font-mono text-[10px] font-normal text-slate-400">
          {transfers.length}
        </span>
      </div>
      <div className="flex max-h-[190px] flex-col gap-1.5 overflow-y-auto pr-0.5">
        {transfers.map((t) => {
          const dir = directionMeta(t)
          const DirIcon = dir.icon
          const st = STATUS_META[t.status] ?? { label: t.status, cls: 'text-slate-400' }
          const total = t.total_bytes || 0
          const done = t.transferred_bytes || 0
          const pct = total > 0 ? Math.min(100, Math.round((done / total) * 100)) : t.status === 'done' ? 100 : 0
          const srcName = t.src_connection_name || (t.src_connection_id ? `连接 #${t.src_connection_id}` : '?')
          const dstName = t.dst_connection_name || (t.dst_connection_id ? `连接 #${t.dst_connection_id}` : '?')
          return (
            <div
              key={t.id}
              className="rounded-xl border border-white/8 bg-white/[0.025] px-2.5 py-2"
              data-testid={`transfer-row-${t.id}`}
              data-status={t.status}
            >
              <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11.5px]">
                <span className="inline-flex shrink-0 items-center gap-1 rounded bg-cyan-400/10 px-1.5 py-px text-[10px] text-cyan-200">
                  <DirIcon size={10} /> {dir.label}
                  {t.kind === 'dir' ? '目录' : ''}
                </span>
                <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-slate-300" title={`${srcName}:${t.src_path} → ${dstName}:${t.dst_path}`}>
                  {srcName}:{t.src_path || '—'} → {dstName}:{t.dst_path || '—'}
                </span>
                <span className={`inline-flex shrink-0 items-center gap-1 text-[10.5px] ${st.cls}`}>
                  {t.status === 'running' && <Loader2 size={10} className="animate-spin" />}
                  {t.status === 'done' && <CircleCheck size={10} />}
                  {t.status === 'failed' && <CircleX size={10} />}
                  {t.status === 'canceled' && <Ban size={10} />}
                  {st.label}
                </span>
                {t.status === 'running' ? (
                  <button
                    type="button"
                    onClick={() => onCancel(t.id)}
                    data-testid={`transfer-cancel-${t.id}`}
                    title="取消传输"
                    className="inline-flex shrink-0 items-center gap-1 rounded-lg border border-rose-300/25 bg-rose-500/8 px-1.5 py-0.5 text-[10.5px] text-rose-200 hover:bg-rose-500/15"
                  >
                    <X size={10} /> 取消
                  </button>
                ) : (
                  <button
                    type="button"
                    onClick={() => onClear(t.id)}
                    data-testid={`transfer-clear-${t.id}`}
                    title="清除记录"
                    className="inline-flex shrink-0 items-center gap-1 rounded-lg border border-white/10 bg-white/[0.03] px-1.5 py-0.5 text-[10.5px] text-slate-400 hover:border-cyan-300/35 hover:text-cyan-200"
                  >
                    <Trash2 size={10} /> 清除
                  </button>
                )}
              </div>
              <div className="mt-1.5 flex items-center gap-2">
                <div className="h-1.5 min-w-0 flex-1 overflow-hidden rounded-full bg-white/8">
                  <div
                    className={[
                      'h-full rounded-full transition-[width] duration-300',
                      t.status === 'done'
                        ? 'bg-emerald-400/80'
                        : t.status === 'failed'
                          ? 'bg-rose-400/80'
                          : t.status === 'canceled'
                            ? 'bg-slate-500'
                            : 'bg-gradient-to-r from-cyan-400 to-blue-500',
                    ].join(' ')}
                    style={{ width: `${pct}%` }}
                  />
                </div>
                <span className="shrink-0 font-mono text-[10.5px] text-slate-400">
                  {formatBytes(done)} / {total > 0 ? formatBytes(total) : '未知'}
                  {total > 0 ? ` · ${pct}%` : ''}
                </span>
              </div>
              {t.error && (
                <div className="mt-1 break-words text-[10.5px] text-rose-300" data-testid="transfer-error">
                  {t.error}
                </div>
              )}
            </div>
          )
        })}
      </div>
    </div>
  )
}
