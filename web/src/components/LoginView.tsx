import { useEffect, useRef, useState } from 'react'
import { Eye, EyeOff, KeyRound, Lock, ShieldCheck, TriangleAlert } from 'lucide-react'
import { ApiError } from '../api/client'
import { authLogin, authSetup, type AuthStatus } from '../api/ssh'

export type LoginMode = 'setup' | 'login' | 'unlock'

interface LoginViewProps {
  mode: LoginMode
  /** Called with the fresh auth status after a successful setup/login/unlock. */
  onDone: (status: AuthStatus) => void
  /** Rendered as a centered modal over the app (used for the 423 unlock dialog). */
  asDialog?: boolean
  onCancel?: () => void
}

const MIN_PASSWORD_LEN = 8

/**
 * Login gate / unlock dialog. Three modes:
 *  - setup:  first run, set the admin password (twice, >= 8 chars)
 *  - login:  sign in with the admin password
 *  - unlock: session still valid but the credential vault (KEK) is locked (423)
 */
export function LoginView({ mode, onDone, asDialog, onCancel }: LoginViewProps) {
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [show, setShow] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)

  useEffect(() => {
    inputRef.current?.focus()
  }, [mode])

  useEffect(() => {
    if (!asDialog) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !busy) onCancel?.()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [asDialog, busy, onCancel])

  const isSetup = mode === 'setup'
  const title =
    mode === 'setup' ? '设置管理员密码' : mode === 'login' ? '登录 LANtern' : '解锁凭据'
  const subtitle =
    mode === 'setup'
      ? '首次使用需要设置管理员密码（至少 8 位）。该密码同时作为 SSH 凭据的加密主密钥，请妥善保管——忘记后只能通过 LANTERN_AUTH_RESET=1 重置。'
      : mode === 'login'
        ? '请输入管理员密码以继续。'
        : '服务重启后内存中的凭据密钥已清空。请输入管理员密码重新解锁 SSH 操作；已打开的页面会继续工作。'

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (busy) return
    setError(null)
    if (isSetup) {
      if (password.length < MIN_PASSWORD_LEN) {
        setError(`密码至少 ${MIN_PASSWORD_LEN} 位`)
        return
      }
      if (password !== confirm) {
        setError('两次输入的密码不一致')
        return
      }
    } else if (!password) {
      setError('请输入密码')
      return
    }
    setBusy(true)
    try {
      const status = isSetup ? await authSetup(password) : await authLogin(password)
      setPassword('')
      setConfirm('')
      onDone(status)
    } catch (err) {
      if (err instanceof ApiError) {
        if (err.status === 429) {
          setError(`${err.message || '尝试次数过多'}，请稍后再试`)
        } else if (err.status === 403) {
          setError(err.message || '密码错误')
        } else if (err.status === 409 && isSetup) {
          setError('管理员已初始化，请刷新页面后登录')
        } else if (err.status === 0) {
          setError('无法连接后端服务')
        } else {
          setError(err.message || '请求失败')
        }
      } else {
        setError(err instanceof Error ? err.message : '请求失败')
      }
    } finally {
      setBusy(false)
    }
  }

  const inputCls =
    'w-full rounded-xl border border-white/10 bg-white/[0.04] px-3 py-2.5 pr-10 text-[13px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-cyan-300/50 focus:bg-white/[0.06]'

  const body = (
    <form
      onSubmit={(e) => void submit(e)}
      className={[
        'w-full',
        asDialog
          ? 'glass-strong max-h-[calc(100dvh-1rem)] max-w-[min(400px,calc(100vw-1rem))] overflow-y-auto rounded-2xl p-5'
          : 'glass w-full max-w-[400px] rounded-2xl p-6 sm:p-7',
      ].join(' ')}
      data-testid={`login-form-${mode}`}
      role={asDialog ? 'dialog' : undefined}
      aria-modal={asDialog ? 'true' : undefined}
      aria-label={title}
    >
      <div className="mb-4 flex items-center gap-3">
        <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border border-cyan-300/30 bg-cyan-400/12 text-cyan-200">
          {mode === 'setup' ? <ShieldCheck size={18} /> : mode === 'unlock' ? <KeyRound size={18} /> : <Lock size={18} />}
        </span>
        <div className="min-w-0">
          <div className="text-[15px] font-semibold text-slate-100">{title}</div>
          <div className="text-[11px] text-slate-500">
            LAN<span className="text-cyan-300">tern</span> · 全站登录保护
          </div>
        </div>
      </div>
      <p className="mb-4 text-[12px] leading-relaxed text-slate-400">{subtitle}</p>

      <label className="mb-3 block">
        <span className="mb-1.5 block text-[11.5px] text-slate-400">{isSetup ? '新密码' : '管理员密码'}</span>
        <div className="relative">
          <input
            ref={inputRef}
            type={show ? 'text' : 'password'}
            value={password}
            autoComplete={isSetup ? 'new-password' : 'current-password'}
            onChange={(e) => setPassword(e.target.value)}
            placeholder={isSetup ? `至少 ${MIN_PASSWORD_LEN} 位` : '输入密码'}
            data-testid="login-password"
            className={inputCls}
          />
          <button
            type="button"
            onClick={() => setShow((v) => !v)}
            aria-label={show ? '隐藏密码' : '显示密码'}
            tabIndex={-1}
            className="absolute top-1/2 right-2.5 -translate-y-1/2 rounded p-1 text-slate-500 hover:text-slate-200"
          >
            {show ? <EyeOff size={14} /> : <Eye size={14} />}
          </button>
        </div>
      </label>

      {isSetup && (
        <label className="mb-3 block">
          <span className="mb-1.5 block text-[11.5px] text-slate-400">确认密码</span>
          <input
            type={show ? 'text' : 'password'}
            value={confirm}
            autoComplete="new-password"
            onChange={(e) => setConfirm(e.target.value)}
            placeholder="再次输入新密码"
            data-testid="login-confirm"
            className={inputCls}
          />
          {password && confirm && password !== confirm && (
            <span className="mt-1 block text-[11px] text-amber-300">两次输入不一致</span>
          )}
        </label>
      )}

      {error && (
        <div
          className="mb-3 flex items-start gap-2 rounded-xl border border-rose-300/30 bg-rose-500/12 px-3 py-2 text-[11.5px] leading-relaxed text-rose-200"
          role="alert"
          data-testid="login-error"
        >
          <TriangleAlert size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 break-words">{error}</span>
        </div>
      )}

      <div className="mt-5 flex items-center justify-end gap-2">
        {asDialog && (
          <button
            type="button"
            onClick={onCancel}
            disabled={busy}
            className="rounded-xl px-3.5 py-2 text-[12.5px] text-slate-400 transition-colors hover:bg-white/[0.06] hover:text-slate-200 disabled:opacity-50"
          >
            取消
          </button>
        )}
        <button
          type="submit"
          disabled={busy || (isSetup ? password.length < MIN_PASSWORD_LEN || password !== confirm : !password)}
          data-testid="login-submit"
          className="flex-1 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-2.5 text-[13px] font-semibold text-slate-950 shadow-[0_0_20px_-4px_rgba(34,211,238,0.7)] transition-opacity hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-45 sm:flex-none sm:px-5"
        >
          {busy
            ? '请稍候…'
            : mode === 'setup'
              ? '设置并进入'
              : mode === 'unlock'
                ? '解锁'
                : '登录'}
        </button>
      </div>

      <div className="mt-4 border-t border-white/6 pt-3 text-[10.5px] leading-relaxed text-slate-500" data-testid="login-http-warning">
        提示：当前页面通过明文 HTTP 传输，密码未加密；建议仅在可信局域网 / Tailscale 内使用，后续可加 HTTPS。
      </div>
    </form>
  )

  if (asDialog) {
    return (
      <div
        className="fixed inset-0 z-[1000] flex items-center justify-center bg-black/60 p-2 backdrop-blur-sm"
        onMouseDown={(e) => {
          if (e.target === e.currentTarget && !busy) onCancel?.()
        }}
      >
        {body}
      </div>
    )
  }

  return (
    <div className="relative flex h-full min-h-dvh items-center justify-center overflow-auto p-4 text-slate-200">
      <div className="pointer-events-none fixed inset-0 -z-10 bg-[radial-gradient(ellipse_at_top,rgba(30,58,138,0.32),transparent_55%),radial-gradient(ellipse_at_bottom_right,rgba(8,145,178,0.16),transparent_50%)]" />
      {body}
    </div>
  )
}
