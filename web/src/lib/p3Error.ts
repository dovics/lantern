import { ApiError } from '../api/client'

/** True when the backend does not implement a Phase 3 endpoint yet (404/501). */
export function isP3NotReady(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 404 || err.status === 501)
}

/** True for "endpoint exists but feature disabled/unavailable" (503). */
export function isP3Unavailable(err: unknown): boolean {
  return err instanceof ApiError && err.status === 503
}

export function p3ErrorText(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 404 || err.status === 501)
      return '接口暂未提供（404）——Phase 3 后端尚未就绪，更新后端后此处会自动出现数据。'
    if (err.status === 503) return `服务暂不可用（503）：${err.message || '未启用'}`
    if (err.status === 0) return '无法连接后端服务（当前可能为演示模式）。'
    if (err.status === 400) return err.message || '请求参数有误'
    return err.message || `请求失败（HTTP ${err.status}）`
  }
  if (err instanceof Error) return err.message
  return '未知错误'
}

/** Error body text (prefers backend `error` field). */
export function p3ErrMsg(err: unknown, fallback = '操作失败'): string {
  if (err instanceof ApiError) {
    if (isP3NotReady(err)) return 'Phase 3 后端尚未就绪（404）'
    if (err.status === 503) return `服务暂不可用（503）：${err.message || '未启用'}`
    return err.message || fallback
  }
  if (err instanceof Error) return err.message || fallback
  return fallback
}
