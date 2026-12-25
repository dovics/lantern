import { AlertTriangle, Info, RefreshCw } from 'lucide-react'
import { ApiError } from '../api/client'

/** True when the backend does not implement a Phase 2 endpoint yet (404/501). */
export function isBackendNotReady(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 404 || err.status === 501)
}

/** True for "endpoint exists but feature disabled/unavailable" (503). */
export function isBackendUnavailable(err: unknown): boolean {
  return err instanceof ApiError && err.status === 503
}

export function phase2ErrorText(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 404 || err.status === 501)
      return '接口暂未提供（404）——Phase 2 后端尚未就绪，更新后端后此处会自动出现数据。'
    if (err.status === 503) return `服务暂不可用（503）：${err.message || '未启用'}`
    if (err.status === 0) return '无法连接后端服务（当前可能为演示模式）。'
    if (err.status === 400) return err.message || '请求参数有误'
    return err.message || `请求失败（HTTP ${err.status}）`
  }
  if (err instanceof Error) return err.message
  return '未知错误'
}

export function BackendNotReadyCard({
  title,
  text,
  onRetry,
  testId,
  tone = 'muted',
}: {
  title: string
  text: string
  onRetry?: () => void
  testId?: string
  tone?: 'muted' | 'error'
}) {
  const Icon = tone === 'error' ? AlertTriangle : Info
  return (
    <div
      className="glass flex flex-col items-center gap-3 rounded-2xl px-7 py-8 text-center"
      data-testid={testId}
    >
      <div
        className={[
          'flex h-12 w-12 items-center justify-center rounded-full border',
          tone === 'error'
            ? 'border-rose-300/30 bg-rose-400/10 text-rose-200'
            : 'border-cyan-300/25 bg-cyan-400/10 text-cyan-200',
        ].join(' ')}
      >
        <Icon size={22} />
      </div>
      <div className="text-[14px] font-semibold text-slate-100">{title}</div>
      <div className="max-w-[480px] text-[12px] leading-relaxed text-slate-400">{text}</div>
      {onRetry && (
        <button
          type="button"
          onClick={onRetry}
          className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-1.5 text-[12px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
        >
          <RefreshCw size={13} /> 重试
        </button>
      )}
    </div>
  )
}
