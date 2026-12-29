import { useEffect, useRef, useState } from 'react'
import { Eye, EyeOff, KeyRound } from 'lucide-react'
import type { SshConnection, TempCreds } from '../../api/ssh'

interface CredDialogProps {
  conn: SshConnection
  /** Purpose text shown under the title (e.g. "浏览文件" / "测试连接"). */
  purpose?: string
  initial?: TempCreds | null
  onCancel: () => void
  onConfirm: (creds: TempCreds) => void
}

/**
 * One-shot credential dialog for connections without a saved secret. Values
 * live only in component memory and are sent as X-Ssh-Temp-Cred / one-shot
 * body fields; they are never persisted.
 */
export function CredDialog({ conn, purpose, initial, onCancel, onConfirm }: CredDialogProps) {
  const [authType, setAuthType] = useState<'password' | 'key'>(conn.auth_type === 'key' ? 'key' : 'password')
  const [password, setPassword] = useState(initial?.password ?? '')
  const [privateKey, setPrivateKey] = useState(initial?.private_key ?? '')
  const [passphrase, setPassphrase] = useState(initial?.passphrase ?? '')
  const [show, setShow] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const firstRef = useRef<HTMLInputElement | HTMLTextAreaElement | null>(null)

  useEffect(() => {
    firstRef.current?.focus()
  }, [])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onCancel()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onCancel])

  const submit = (e: React.FormEvent) => {
    e.preventDefault()
    if (authType === 'password') {
      if (!password) {
        setError('请输入密码')
        return
      }
      onConfirm({ password })
      return
    }
    if (!privateKey.trim()) {
      setError('请粘贴私钥（OpenSSH / PEM 文本）')
      return
    }
    onConfirm(passphrase ? { private_key: privateKey, passphrase } : { private_key: privateKey })
  }

  const inputCls =
    'w-full rounded-xl border border-white/10 bg-white/[0.04] px-3 py-2 text-[13px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-cyan-300/50 focus:bg-white/[0.06]'

  return (
    <div
      className="fixed inset-0 z-[980] flex items-center justify-center bg-black/60 p-2 backdrop-blur-sm"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onCancel()
      }}
      role="dialog"
      aria-modal="true"
      aria-label="输入临时凭据"
      data-testid="cred-dialog"
    >
      <form
        onSubmit={submit}
        className="glass-strong max-h-[calc(100dvh-1rem)] w-full max-w-[min(440px,calc(100vw-1rem))] overflow-y-auto rounded-2xl p-5"
      >
        <div className="mb-1 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
          <KeyRound size={15} className="text-cyan-300" />
          临时凭据
        </div>
        <div className="mb-3 text-[11.5px] leading-relaxed text-slate-500">
          连接「{conn.name}」未保存凭据{purpose ? `（${purpose}）` : ''}。请输入一次性凭据——仅保存在当前页面内存，
          不落盘、不写入连接配置。
        </div>

        <div className="mb-3 flex rounded-xl border border-white/10 bg-white/[0.03] p-0.5" role="group" aria-label="认证方式">
          {(
            [
              ['password', '密码'],
              ['key', '私钥'],
            ] as const
          ).map(([k, label]) => (
            <button
              key={k}
              type="button"
              onClick={() => {
                setAuthType(k)
                setError(null)
              }}
              aria-pressed={authType === k}
              data-testid={`cred-auth-${k}`}
              className={[
                'flex-1 rounded-lg px-2.5 py-1.5 text-[12px] transition-colors',
                authType === k ? 'bg-cyan-400/18 text-cyan-100' : 'text-slate-400 hover:text-slate-200',
              ].join(' ')}
            >
              {label}
            </button>
          ))}
        </div>

        {authType === 'password' ? (
          <label className="mb-3 block">
            <span className="mb-1.5 block text-[11.5px] text-slate-400">密码</span>
            <div className="relative">
              <input
                ref={(el) => {
                  firstRef.current = el
                }}
                type={show ? 'text' : 'password'}
                value={password}
                autoComplete="off"
                onChange={(e) => {
                  setPassword(e.target.value)
                  setError(null)
                }}
                placeholder="SSH 登录密码"
                data-testid="cred-password"
                className={inputCls + ' pr-10'}
              />
              <button
                type="button"
                onClick={() => setShow((v) => !v)}
                aria-label={show ? '隐藏' : '显示'}
                tabIndex={-1}
                className="absolute top-1/2 right-2.5 -translate-y-1/2 rounded p-1 text-slate-500 hover:text-slate-200"
              >
                {show ? <EyeOff size={14} /> : <Eye size={14} />}
              </button>
            </div>
          </label>
        ) : (
          <>
            <label className="mb-3 block">
              <span className="mb-1.5 block text-[11.5px] text-slate-400">私钥</span>
              <textarea
                ref={(el) => {
                  firstRef.current = el
                }}
                value={privateKey}
                rows={5}
                spellCheck={false}
                onChange={(e) => {
                  setPrivateKey(e.target.value)
                  setError(null)
                }}
                placeholder={'-----BEGIN OPENSSH PRIVATE KEY-----\n…'}
                data-testid="cred-private-key"
                className={inputCls + ' resize-y font-mono text-[11.5px]'}
              />
            </label>
            <label className="mb-3 block">
              <span className="mb-1.5 block text-[11.5px] text-slate-400">私钥口令（可选）</span>
              <input
                type={show ? 'text' : 'password'}
                value={passphrase}
                autoComplete="off"
                onChange={(e) => setPassphrase(e.target.value)}
                placeholder="未加密的私钥留空"
                data-testid="cred-passphrase"
                className={inputCls}
              />
            </label>
          </>
        )}

        {error && (
          <div className="mb-3 rounded-xl border border-rose-300/30 bg-rose-500/12 px-3 py-2 text-[11.5px] text-rose-200" role="alert">
            {error}
          </div>
        )}

        <div className="flex justify-end gap-2">
          <button
            type="button"
            onClick={onCancel}
            className="rounded-xl px-3.5 py-2 text-[12.5px] text-slate-400 transition-colors hover:bg-white/[0.06] hover:text-slate-200"
          >
            取消
          </button>
          <button
            type="submit"
            data-testid="cred-submit"
            className="rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 transition-opacity hover:opacity-90"
          >
            继续
          </button>
        </div>
      </form>
    </div>
  )
}
