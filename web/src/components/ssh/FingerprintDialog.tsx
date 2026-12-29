import { Fingerprint, ShieldAlert, ShieldCheck } from 'lucide-react'
import type { HostKeyConflict } from '../../api/ssh'

interface FingerprintDialogProps {
  /** Target description, e.g. "admin@192.168.1.59:22". */
  target: string
  conflict: HostKeyConflict
  busy?: boolean
  /** Label of the primary action (defaults to 信任并继续 / 我已核对并信任新指纹). */
  confirmLabel?: string
  onCancel: () => void
  /** For untrusted: caller retries with trust_host_key:true. For mismatch: caller must POST host-key then retry. */
  onAccept: () => void
}

/**
 * Shared TOFU host-key confirmation dialog (used by ConnectionsTab test,
 * TerminalTab prepare and FilesTab browsing). Red warning copy for a changed
 * fingerprint, neutral copy for first-time trust.
 */
export function FingerprintDialog({ target, conflict, busy, confirmLabel, onCancel, onAccept }: FingerprintDialogProps) {
  const mismatch = conflict.code === 'host_key_mismatch'
  return (
    <div
      className="fixed inset-0 z-[980] flex items-center justify-center bg-black/60 p-2 backdrop-blur-sm"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget && !busy) onCancel()
      }}
      role="dialog"
      aria-modal="true"
      aria-label={mismatch ? '主机指纹已变化' : '首次连接确认'}
      data-testid="fingerprint-dialog"
      data-code={conflict.code}
    >
      <div className="glass-strong max-h-[calc(100dvh-1rem)] w-full max-w-[min(460px,calc(100vw-1rem))] overflow-y-auto rounded-2xl p-5">
        <div className="mb-3 flex items-center gap-2.5">
          <span
            className={[
              'flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border',
              mismatch
                ? 'border-rose-300/40 bg-rose-500/15 text-rose-200'
                : 'border-amber-300/40 bg-amber-400/15 text-amber-200',
            ].join(' ')}
          >
            {mismatch ? <ShieldAlert size={18} /> : <Fingerprint size={18} />}
          </span>
          <div className="min-w-0">
            <div className="text-[14.5px] font-semibold text-slate-100">
              {mismatch ? '主机指纹已变化' : '首次连接确认（未信任的主机指纹）'}
            </div>
            <div className="truncate text-[11px] text-slate-500" title={target}>
              {target}
            </div>
          </div>
        </div>

        {mismatch ? (
          <div
            className="mb-3 rounded-xl border border-rose-300/35 bg-rose-500/12 px-3 py-2.5 text-[12px] leading-relaxed text-rose-100"
            data-testid="fingerprint-mismatch-warning"
          >
            <div className="mb-1 flex items-center gap-1.5 font-semibold text-rose-200">
              <ShieldAlert size={13} /> 警告：该主机之前记录的指纹与本次不一致
            </div>
            可能原因：服务器重装/更换了主机密钥，或者存在中间人攻击。请先通过可信渠道核对新指纹后再继续；本次连接不会发送任何凭据。
          </div>
        ) : (
          <p className="mb-3 text-[12px] leading-relaxed text-slate-400">
            这是首次连接该主机（或连接尚未信任其指纹）。请确认下方指纹与目标主机一致后再继续。
          </p>
        )}

        <div className="mb-4 rounded-xl border border-white/10 bg-white/[0.03] px-3.5 py-3">
          <div className="mb-1 text-[10px] tracking-wider text-slate-500 uppercase">主机指纹（SHA256）</div>
          <div
            className="flex items-start gap-2 font-mono text-[12px] break-all text-slate-100"
            data-testid="fingerprint-value"
          >
            <ShieldCheck size={13} className="mt-0.5 shrink-0 text-cyan-300" />
            <span className="min-w-0">{conflict.host_key_fingerprint || '（后端未返回指纹）'}</span>
          </div>
          {conflict.host_key_algo && (
            <div className="mt-1.5 text-[11px] text-slate-500">
              算法：<span className="font-mono text-slate-300">{conflict.host_key_algo}</span>
            </div>
          )}
          {conflict.error && (
            <div className="mt-2 text-[11px] text-slate-500">后端说明：{conflict.error}</div>
          )}
        </div>

        <div className="flex flex-wrap justify-end gap-2">
          <button
            type="button"
            onClick={onCancel}
            disabled={busy}
            data-testid="fingerprint-cancel"
            className="rounded-xl px-3.5 py-2 text-[12.5px] text-slate-400 transition-colors hover:bg-white/[0.06] hover:text-slate-200 disabled:opacity-50"
          >
            取消
          </button>
          <button
            type="button"
            onClick={onAccept}
            disabled={busy}
            data-testid="fingerprint-accept"
            className={[
              'rounded-xl px-4 py-2 text-[12.5px] font-semibold text-slate-950 transition-opacity hover:opacity-90 disabled:opacity-50',
              mismatch
                ? 'bg-gradient-to-r from-rose-400 to-red-500'
                : 'bg-gradient-to-r from-cyan-400 to-blue-500',
            ].join(' ')}
          >
            {busy ? '处理中…' : (confirmLabel ?? (mismatch ? '我已核对并信任新指纹' : '信任并继续'))}
          </button>
        </div>
      </div>
    </div>
  )
}
