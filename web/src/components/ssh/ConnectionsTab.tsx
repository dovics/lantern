import { useState } from 'react'
import {
  CheckCircle2,
  Fingerprint,
  FolderOpen,
  KeyRound,
  Pencil,
  PlugZap,
  Plus,
  RefreshCw,
  Server,
  Terminal,
  Trash2,
  TriangleAlert,
  XCircle,
} from 'lucide-react'
import { ApiError } from '../../api/client'
import {
  acceptSshHostKey,
  asHostKeyConflict,
  deleteSshConnection,
  isNotImplemented,
  testSshConnection,
  type HostKeyConflict,
  type SshConnection,
  type SshTestResult,
} from '../../api/ssh'
import { FingerprintDialog } from './FingerprintDialog'

interface ConnectionsTabProps {
  connections: SshConnection[]
  loading: boolean
  error: string | null
  /** Backend has no /api/ssh (old backend) or unreachable. */
  unsupported: boolean
  onRetry: () => void
  onCreate: () => void
  onEdit: (conn: SshConnection) => void
  onOpenTerminal: (conn: SshConnection) => void
  onOpenFiles: (conn: SshConnection) => void
  onDeleted: (id: number) => void
  onConfirm: (opts: { title: string; message: string; confirmLabel?: string; danger?: boolean }) => Promise<boolean>
  onToast: (message: string, kind?: 'info' | 'success' | 'warn') => void
  /** 423 locked → open unlock dialog, resolves when unlocked. */
  onLocked: () => Promise<boolean>
  /** Dialog for entering a one-shot credential (connections without saved secret). */
  onNeedCred: (conn: SshConnection, purpose: string) => Promise<{ password?: string; private_key?: string; passphrase?: string } | null>
}

interface TestState {
  kind: 'testing' | 'ok' | 'error'
  result?: SshTestResult
  message?: string
}

export function ConnectionsTab({
  connections,
  loading,
  error,
  unsupported,
  onRetry,
  onCreate,
  onEdit,
  onOpenTerminal,
  onOpenFiles,
  onDeleted,
  onConfirm,
  onToast,
  onLocked,
  onNeedCred,
}: ConnectionsTabProps) {
  const [testState, setTestState] = useState<Record<number, TestState>>({})
  const [deleting, setDeleting] = useState<number | null>(null)
  const [fpConflict, setFpConflict] = useState<{ conn: SshConnection; conflict: HostKeyConflict; busy: boolean } | null>(
    null,
  )

  const credFor = async (conn: SshConnection, purpose: string) => {
    if (conn.has_secret) return {}
    const creds = await onNeedCred(conn, purpose)
    return creds ?? null
  }

  const runTest = async (conn: SshConnection, trustHostKey: boolean) => {
    setTestState((prev) => ({ ...prev, [conn.id]: { kind: 'testing' } }))
    try {
      // For unsaved-credential connections we need one-shot creds (cached in state if already provided).
      let extra: { password?: string; private_key?: string; passphrase?: string } = {}
      if (!conn.has_secret) {
        const creds = await credFor(conn, '测试连接')
        if (!creds) {
          setTestState((prev) => {
            const next = { ...prev }
            delete next[conn.id]
            return next
          })
          return
        }
        extra = creds
      }
      const res = await testSshConnection(conn.id, { trust_host_key: trustHostKey || undefined, ...extra })
      setTestState((prev) => ({ ...prev, [conn.id]: { kind: res.ok ? 'ok' : 'error', result: res, message: res.error } }))
      if (res.ok) onToast(`连接测试成功：${conn.name}`, 'success')
      else onToast(`连接测试失败：${res.error || '未知错误'}`, 'warn')
    } catch (err) {
      const conflict = asHostKeyConflict(err)
      if (conflict) {
        setTestState((prev) => {
          const next = { ...prev }
          delete next[conn.id]
          return next
        })
        setFpConflict({ conn, conflict, busy: false })
        return
      }
      if (err instanceof ApiError && err.status === 423) {
        setTestState((prev) => {
          const next = { ...prev }
          delete next[conn.id]
          return next
        })
        const unlocked = await onLocked()
        if (unlocked) void runTest(conn, trustHostKey)
        return
      }
      const msg = err instanceof Error ? err.message : '未知错误'
      setTestState((prev) => ({ ...prev, [conn.id]: { kind: 'error', message: msg } }))
      onToast(`连接测试失败：${msg}`, 'warn')
    }
  }

  const acceptFingerprint = async () => {
    if (!fpConflict) return
    const { conn, conflict } = fpConflict
    setFpConflict({ ...fpConflict, busy: true })
    try {
      if (conflict.code === 'host_key_mismatch') {
        // Mismatch can only be cleared by persisting the new fingerprint first.
        await acceptSshHostKey(conn.id, conflict.host_key_fingerprint)
        setFpConflict(null)
        void runTest(conn, true)
      } else {
        setFpConflict(null)
        void runTest(conn, true)
      }
    } catch (err) {
      if (err instanceof ApiError && err.status === 423) {
        setFpConflict(null)
        const unlocked = await onLocked()
        if (unlocked) void acceptFingerprint()
        return
      }
      setFpConflict({ ...fpConflict, busy: false })
      onToast(`信任指纹失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
    }
  }

  const handleDelete = async (conn: SshConnection) => {
    const ok = await onConfirm({
      title: '删除 SSH 连接',
      message: `确定删除连接「${conn.name}」？已保存的凭据会一并删除，且不可恢复。`,
      confirmLabel: '删除',
      danger: true,
    })
    if (!ok) return
    setDeleting(conn.id)
    try {
      await deleteSshConnection(conn.id)
      onDeleted(conn.id)
      onToast(`已删除连接「${conn.name}」`, 'success')
    } catch (err) {
      if (err instanceof ApiError && err.status === 423) {
        const unlocked = await onLocked()
        if (unlocked) {
          setDeleting(null)
          void handleDelete(conn)
          return
        }
      } else {
        onToast(`删除失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
      }
    } finally {
      setDeleting(null)
    }
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3" data-testid="connections-tab">
      {/* Header */}
      <div className="glass flex shrink-0 flex-wrap items-center gap-2 rounded-2xl px-3.5 py-3 sm:px-4">
        <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
          <Server size={17} />
        </span>
        <div className="min-w-0">
          <div className="text-[14px] font-semibold text-slate-100">SSH 连接</div>
          <div className="truncate text-[11px] text-slate-500">
            已保存 {connections.length} 个连接 · 可关联已发现设备（自动跟随设备 IP）
          </div>
        </div>
        <div className="ml-auto flex items-center gap-1.5">
          <button
            type="button"
            onClick={onRetry}
            disabled={loading}
            title="刷新连接列表"
            data-testid="connections-refresh"
            className="flex items-center gap-1.5 rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-1.5 text-[12px] text-slate-200 transition-colors hover:border-cyan-300/40 hover:text-cyan-100 disabled:opacity-50"
          >
            <RefreshCw size={13} className={loading ? 'animate-spin' : ''} />
            <span className="hidden sm:inline">刷新</span>
          </button>
          <button
            type="button"
            onClick={onCreate}
            data-testid="connections-create"
            disabled={unsupported}
            className="flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-3 py-1.5 text-[12px] font-semibold text-slate-950 transition-opacity hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-45"
          >
            <Plus size={13} /> 新建连接
          </button>
        </div>
      </div>

      {/* Body */}
      <div className="min-h-0 flex-1 overflow-y-auto pr-0.5">
        {unsupported ? (
          <div className="flex h-full items-center justify-center p-4" data-testid="ssh-unsupported">
            <div className="glass flex max-w-[460px] flex-col items-center gap-3 rounded-2xl px-6 py-8 text-center">
              <div className="flex h-12 w-12 items-center justify-center rounded-full border border-amber-300/30 bg-amber-400/10 text-amber-200">
                <TriangleAlert size={22} />
              </div>
              <div className="text-[14.5px] font-semibold text-slate-100">当前后端不支持 SSH（请更新后端）</div>
              <div className="text-[12px] leading-relaxed text-slate-400">
                后端没有提供 /api/ssh 接口（或服务不可达）。更新后端并重启后，这里会自动出现 SSH 连接管理。
              </div>
              <button
                type="button"
                onClick={onRetry}
                className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-1.5 text-[12px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
              >
                <RefreshCw size={13} /> 重试
              </button>
            </div>
          </div>
        ) : loading && connections.length === 0 ? (
          <div className="flex flex-col gap-2">
            {Array.from({ length: 3 }).map((_, i) => (
              <div key={i} className="glass h-[92px] animate-pulse rounded-2xl opacity-60" />
            ))}
          </div>
        ) : error && connections.length === 0 ? (
          <div className="flex h-full items-center justify-center p-4" data-testid="connections-error">
            <div className="glass flex max-w-[460px] flex-col items-center gap-3 rounded-2xl px-6 py-8 text-center">
              <div className="flex h-12 w-12 items-center justify-center rounded-full border border-rose-300/30 bg-rose-400/10 text-rose-200">
                <XCircle size={22} />
              </div>
              <div className="text-[14.5px] font-semibold text-slate-100">读取 SSH 连接失败</div>
              <div className="text-[12px] leading-relaxed text-slate-400">{error}</div>
              <button
                type="button"
                onClick={onRetry}
                className="mt-1 flex items-center gap-1.5 rounded-xl border border-white/12 bg-white/[0.04] px-4 py-1.5 text-[12px] text-slate-200 hover:border-cyan-300/40 hover:text-cyan-100"
              >
                <RefreshCw size={13} /> 重试
              </button>
            </div>
          </div>
        ) : connections.length === 0 ? (
          <div className="flex h-full items-center justify-center p-4" data-testid="connections-empty">
            <div className="glass flex max-w-[460px] flex-col items-center gap-3 rounded-2xl px-6 py-8 text-center">
              <div className="flex h-12 w-12 items-center justify-center rounded-full border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
                <Terminal size={22} />
              </div>
              <div className="text-[14px] font-semibold text-slate-100">还没有 SSH 连接</div>
              <div className="max-w-[440px] text-[12px] leading-relaxed text-slate-400">
                新建连接并关联已发现的设备（自动跟随设备 IP），即可打开交互终端、浏览与传输文件。
                也可以从「设备列表」或「服务目录」的 SSH 入口一键创建。
              </div>
              <button
                type="button"
                onClick={onCreate}
                className="mt-1 flex items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-1.5 text-[12px] font-semibold text-slate-950 hover:opacity-90"
              >
                <Plus size={13} /> 新建连接
              </button>
            </div>
          </div>
        ) : (
          <div className="flex flex-col gap-2">
            {connections.map((c) => {
              const st = testState[c.id]
              const hostLine = c.effective_host || c.resolved_host || c.host || '—'
              const follow = c.device_id != null && !c.host
              const credLabel = c.has_secret
                ? c.auth_type === 'key'
                  ? `已保存私钥${c.secret_hint ? `（${c.secret_hint}）` : ''}`
                  : '已保存密码'
                : '未保存凭据'
              return (
                <article
                  key={c.id}
                  className="glass rounded-2xl p-3.5 transition-colors hover:border-cyan-300/20"
                  data-testid={`connection-card-${c.id}`}
                  data-connection-name={c.name}
                >
                  <div className="flex flex-wrap items-start gap-3">
                    <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
                      <Server size={18} />
                    </span>
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="truncate text-[13.5px] font-semibold text-slate-100" title={c.name}>
                          {c.name}
                        </span>
                        {c.device && (
                          <span className="inline-flex items-center gap-1 rounded bg-white/[0.05] px-1.5 py-px text-[10px] text-slate-300">
                            <span className={`h-1.5 w-1.5 rounded-full ${c.device.online ? 'bg-emerald-400' : 'bg-slate-500'}`} />
                            {c.device.name || `设备 #${c.device.id}`}
                            {follow ? ' · 跟随' : ''}
                          </span>
                        )}
                        <span
                          className={[
                            'inline-flex items-center gap-1 rounded px-1.5 py-px text-[10px]',
                            c.has_secret
                              ? 'bg-emerald-400/12 text-emerald-300'
                              : 'bg-amber-400/12 text-amber-200',
                          ].join(' ')}
                          data-testid="conn-cred-badge"
                        >
                          <KeyRound size={9} /> {credLabel}
                        </span>
                        {c.host_key_fingerprint ? (
                          <span
                            className="inline-flex max-w-[200px] items-center gap-1 truncate rounded bg-cyan-400/10 px-1.5 py-px font-mono text-[10px] text-cyan-200"
                            title={`已信任主机指纹（${c.host_key_algo || '未知算法'}）：${c.host_key_fingerprint}`}
                            data-testid="conn-fp-trusted"
                          >
                            <Fingerprint size={9} className="shrink-0" /> 指纹已信任
                          </span>
                        ) : (
                          <span
                            className="inline-flex items-center gap-1 rounded bg-white/[0.05] px-1.5 py-px text-[10px] text-slate-400"
                            title="首次连接时会弹出主机指纹确认"
                            data-testid="conn-fp-untrusted"
                          >
                            <Fingerprint size={9} /> 指纹未信任
                          </span>
                        )}
                      </div>
                      <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-[11.5px] text-slate-300">
                        <span className="truncate">
                          {c.username || '（无用户名）'}@{hostLine}:{c.port}
                        </span>
                        {follow && c.resolved_host && (
                          <span className="text-[10px] text-slate-500">自动解析自设备</span>
                        )}
                        {!follow && c.host && c.device && (
                          <span className="text-[10px] text-slate-500">手动地址覆盖</span>
                        )}
                      </div>
                      {(c.note || c.default_dir) && (
                        <div className="mt-0.5 truncate text-[11px] text-slate-500" title={c.note || c.default_dir}>
                          {c.note || ''}
                          {c.default_dir ? <span className="ml-1.5 font-mono text-[10.5px] text-slate-600">起始目录 {c.default_dir}</span> : null}
                        </div>
                      )}
                    </div>

                    <div className="flex flex-wrap items-center gap-1.5">
                      <ActionBtn
                        title="打开终端"
                        testId="conn-terminal"
                        primary
                        onClick={() => onOpenTerminal(c)}
                      >
                        <Terminal size={12} /> 终端
                      </ActionBtn>
                      <ActionBtn title="浏览文件" testId="conn-files" onClick={() => onOpenFiles(c)}>
                        <FolderOpen size={12} /> 文件
                      </ActionBtn>
                      <ActionBtn
                        title="测试连接（延迟 / 版本 / 主机指纹）"
                        testId="conn-test"
                        disabled={st?.kind === 'testing'}
                        onClick={() => void runTest(c, false)}
                      >
                        <PlugZap size={12} className={st?.kind === 'testing' ? 'animate-pulse' : ''} />
                        {st?.kind === 'testing' ? '测试中…' : '测试'}
                      </ActionBtn>
                      <ActionBtn title="编辑" testId="conn-edit" onClick={() => onEdit(c)}>
                        <Pencil size={12} /> 编辑
                      </ActionBtn>
                      <ActionBtn
                        title="删除"
                        testId="conn-delete"
                        danger
                        disabled={deleting === c.id}
                        onClick={() => void handleDelete(c)}
                      >
                        <Trash2 size={12} /> {deleting === c.id ? '删除中…' : '删除'}
                      </ActionBtn>
                    </div>
                  </div>

                  {/* Test result strip */}
                  {st && st.kind !== 'testing' && (
                    <div
                      className={[
                        'mt-2.5 rounded-xl border px-3 py-2 text-[11.5px] leading-relaxed',
                        st.kind === 'ok'
                          ? 'border-emerald-300/25 bg-emerald-400/8 text-emerald-100'
                          : 'border-rose-300/25 bg-rose-500/10 text-rose-200',
                      ].join(' ')}
                      data-testid="conn-test-result"
                      role="status"
                    >
                      {st.kind === 'ok' ? (
                        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
                          <span className="flex items-center gap-1 font-medium text-emerald-300">
                            <CheckCircle2 size={12} /> 连接成功
                          </span>
                          {st.result?.latency_ms != null && (
                            <span className="font-mono">{st.result.latency_ms} ms</span>
                          )}
                          {st.result?.server_version && (
                            <span className="truncate font-mono text-[11px] text-slate-300">{st.result.server_version}</span>
                          )}
                          {st.result?.host_key_fingerprint && (
                            <span className="break-all font-mono text-[10.5px] text-slate-400">
                              {st.result.host_key_algo ? `${st.result.host_key_algo} ` : ''}
                              {st.result.host_key_fingerprint}
                              {st.result.host_key_new ? '（新指纹，未写入配置）' : ''}
                            </span>
                          )}
                        </div>
                      ) : (
                        <span className="flex items-start gap-1.5">
                          <XCircle size={12} className="mt-0.5 shrink-0" />
                          <span className="min-w-0 break-words">连接失败：{st.message || '未知错误'}</span>
                        </span>
                      )}
                    </div>
                  )}
                </article>
              )
            })}
          </div>
        )}
      </div>

      {fpConflict && (
        <FingerprintDialog
          target={`${fpConflict.conn.username || '（无用户名）'}@${fpConflict.conn.effective_host || fpConflict.conn.host || fpConflict.conn.resolved_host || '—'}:${fpConflict.conn.port}（${fpConflict.conn.name}）`}
          conflict={fpConflict.conflict}
          busy={fpConflict.busy}
          onCancel={() => setFpConflict(null)}
          onAccept={() => void acceptFingerprint()}
        />
      )}
    </div>
  )
}

function ActionBtn({
  title,
  testId,
  primary,
  danger,
  disabled,
  onClick,
  children,
}: {
  title: string
  testId: string
  primary?: boolean
  danger?: boolean
  disabled?: boolean
  onClick: () => void
  children: React.ReactNode
}) {
  return (
    <button
      type="button"
      title={title}
      data-testid={testId}
      disabled={disabled}
      onClick={onClick}
      className={[
        'flex items-center gap-1 rounded-xl px-2.5 py-1.5 text-[11.5px] font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-45',
        primary
          ? 'bg-gradient-to-r from-cyan-400 to-blue-500 text-slate-950 hover:opacity-90'
          : danger
            ? 'border border-rose-300/25 bg-rose-500/8 text-rose-200 hover:bg-rose-500/15'
            : 'border border-white/10 bg-white/[0.04] text-slate-300 hover:border-cyan-300/40 hover:text-cyan-100',
      ].join(' ')}
    >
      {children}
    </button>
  )
}

/** Convenience wrapper so callers can distinguish "old backend" from real errors. */
export function classifyConnectionsError(err: unknown): { unsupported: boolean; message: string } {
  if (isNotImplemented(err)) return { unsupported: true, message: err instanceof Error ? err.message : '404' }
  return { unsupported: false, message: err instanceof Error ? err.message : '未知错误' }
}
