import { useEffect, useState } from 'react'

interface BoardDialogProps {
  mode: 'create' | 'rename'
  initialName?: string
  saving?: boolean
  error?: string | null
  onCancel: () => void
  onSubmit: (name: string) => void
}

/**
 * Dark-glass modal for creating / renaming a custom topology board.
 * Name is validated 1–40 chars; backend errors (duplicate, limit reached)
 * are displayed inline via `error`.
 */
export function BoardDialog({ mode, initialName = '', saving, error, onCancel, onSubmit }: BoardDialogProps) {
  const [name, setName] = useState(initialName)
  const [touched, setTouched] = useState(false)

  useEffect(() => {
    setName(initialName)
    setTouched(false)
  }, [initialName, mode])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onCancel()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onCancel])

  const trimmed = name.trim()
  const len = Array.from(trimmed).length
  const localError = len === 0 ? '请输入面板名称' : len > 40 ? '名称最多 40 个字符' : null
  const shownError = (localError && touched ? localError : null) || error || (localError && touched ? localError : null)

  const submit = (e: React.FormEvent) => {
    e.preventDefault()
    setTouched(true)
    if (localError) return
    onSubmit(trimmed)
  }

  return (
    <div
      className="fixed inset-0 z-[900] flex items-center justify-center bg-black/60 p-4 backdrop-blur-sm"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onCancel()
      }}
      role="dialog"
      aria-modal="true"
      aria-label={mode === 'create' ? '新建面板' : '重命名面板'}
      data-testid="board-dialog"
      data-mode={mode}
    >
      <form
        onSubmit={submit}
        className="glass-strong max-h-[calc(100dvh-1rem)] w-full max-w-[min(400px,calc(100vw-1rem))] overflow-y-auto rounded-2xl p-5 shadow-[0_24px_80px_-24px_rgba(0,0,0,0.9)]"
      >
        <div className="text-[14px] font-semibold text-slate-100">
          {mode === 'create' ? '新建自定义面板' : '重命名面板'}
        </div>
        <div className="mt-1 text-[11.5px] leading-relaxed text-slate-400">
          {mode === 'create'
            ? '在独立画布中自由安排常用节点的位置，可创建多个面板随时切换。'
            : '修改面板名称，节点位置与保存的坐标不受影响。'}
        </div>
        <label className="mt-4 block text-[11px] font-medium text-slate-400" htmlFor="board-name-input">
          面板名称
        </label>
        <input
          id="board-name-input"
          autoFocus
          value={name}
          maxLength={60}
          onChange={(e) => {
            setName(e.target.value)
            setTouched(true)
          }}
          onBlur={() => setTouched(true)}
          placeholder="例如：常用设备"
          data-testid="board-dialog-name"
          className="mt-1.5 w-full rounded-xl border border-white/12 bg-white/[0.04] px-3 py-2 text-[13px] text-slate-100 placeholder:text-slate-600 focus:border-cyan-300/45 focus:outline-none"
        />
        <div className="mt-1 flex items-center justify-between text-[10.5px]">
          <span className={shownError ? 'text-rose-300' : 'text-slate-600'} data-testid="board-dialog-error">
            {shownError || '留空将使用默认名称'}
          </span>
          <span className={`font-mono ${len > 40 ? 'text-rose-300' : 'text-slate-600'}`}>{len}/40</span>
        </div>
        <div className="mt-5 flex items-center justify-end gap-2">
          <button
            type="button"
            onClick={onCancel}
            data-testid="board-dialog-cancel"
            className="rounded-xl border border-white/10 bg-white/[0.04] px-3.5 py-1.5 text-[12px] text-slate-300 hover:border-white/25 hover:text-slate-100"
          >
            取消
          </button>
          <button
            type="submit"
            disabled={saving}
            data-testid="board-dialog-save"
            className="rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {saving ? '保存中…' : mode === 'create' ? '创建' : '保存'}
          </button>
        </div>
      </form>
    </div>
  )
}
