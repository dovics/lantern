import { useCallback, useEffect, useRef, useState } from 'react'
import { FolderOpen, Plus, Terminal as TerminalIcon, Unplug } from 'lucide-react'
import { ApiError } from '../api/client'
import type { Device } from '../api/types'
import {
  createSshConnection,
  deleteSshConnection,
  fetchAuthStatus,
  isNotImplemented,
  listSshConnections,
  updateSshConnection,
  type SshConnection,
  type SshConnectionInput,
  type TempCreds,
} from '../api/ssh'
import { ConnectionsTab, classifyConnectionsError } from './ssh/ConnectionsTab'
import { ConnectionDialog, type ConnectionPrefill } from './ssh/ConnectionDialog'
import { CredDialog } from './ssh/CredDialog'
import { FilesTab } from './ssh/FilesTab'
import { TerminalTab, type TermStatus } from './ssh/TerminalTab'
import { LoginView } from './LoginView'

export type SshTab = 'terminal' | 'files' | 'connections'

export interface SshRequest {
  key: number
  tab?: SshTab
  connectionId?: number
  deviceId?: number
  host?: string
  port?: number
  /** Open the new-connection dialog when no matching connection exists. */
  createIfMissing?: boolean
}

interface SshViewProps {
  devices: Device[]
  demo: boolean
  request: SshRequest | null
  onRequestHandled: (key: number) => void
  onToast: (message: string, kind?: 'info' | 'success' | 'warn') => void
}

interface CredPromptState {
  conn: SshConnection
  purpose: string
  initial?: TempCreds | null
  resolve: (creds: TempCreds | null) => void
}

interface ConfirmState {
  title: string
  message: string
  confirmLabel?: string
  danger?: boolean
  resolve: (ok: boolean) => void
}

const TAB_META: { key: SshTab; label: string; icon: typeof TerminalIcon }[] = [
  { key: 'terminal', label: '终端', icon: TerminalIcon },
  { key: 'files', label: '文件', icon: FolderOpen },
  { key: 'connections', label: '连接', icon: Unplug },
]

export function SshView({ devices, demo, request, onRequestHandled, onToast }: SshViewProps) {
  const [connections, setConnections] = useState<SshConnection[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [unsupported, setUnsupported] = useState(false)
  const [tab, setTab] = useState<SshTab>('connections')
  const [selectedId, setSelectedId] = useState<number | null>(null)
  const [initialFilesConn, setInitialFilesConn] = useState<number | null>(null)

  const [dialog, setDialog] = useState<{ open: boolean; editing: SshConnection | null; prefill: ConnectionPrefill | null }>({
    open: false,
    editing: null,
    prefill: null,
  })
  const [credPrompt, setCredPrompt] = useState<CredPromptState | null>(null)
  const [confirmPrompt, setConfirmPrompt] = useState<ConfirmState | null>(null)
  const [unlock, setUnlock] = useState<{ resolve: (ok: boolean) => void } | null>(null)
  const [termStatus, setTermStatus] = useState<{ status: TermStatus; connId: number | null }>({ status: 'idle', connId: null })
  const [termMounted, setTermMounted] = useState(false)

  const refresh = useCallback(async () => {
    try {
      const list = await listSshConnections()
      setConnections(list)
      setUnsupported(false)
      setError(null)
      setLoading(false)
      return list
    } catch (err) {
      const { unsupported: uns, message } = classifyConnectionsError(err)
      if (uns) {
        setUnsupported(true)
        setConnections([])
        setError(null)
      } else {
        setError(message)
      }
      setLoading(false)
      return []
    }
  }, [])

  useEffect(() => {
    void refresh()
  }, [refresh])

  // --- dialogs (promise-based so child components can await them) ---
  const onLocked = useCallback((): Promise<boolean> => {
    return new Promise((resolve) => {
      setUnlock({
        resolve: (ok) => {
          setUnlock(null)
          resolve(ok)
        },
      })
    })
  }, [])

  const onNeedCred = useCallback(
    (conn: SshConnection, purpose: string, initial?: TempCreds | null): Promise<TempCreds | null> => {
      return new Promise((resolve) => {
        setCredPrompt({
          conn,
          purpose,
          initial,
          resolve: (creds) => {
            setCredPrompt(null)
            resolve(creds)
          },
        })
      })
    },
    [],
  )

  const onConfirm = useCallback(
    (opts: { title: string; message: string; confirmLabel?: string; danger?: boolean }): Promise<boolean> => {
      return new Promise((resolve) => {
        setConfirmPrompt({
          ...opts,
          resolve: (ok) => {
            setConfirmPrompt(null)
            resolve(ok)
          },
        })
      })
    },
    [],
  )

  // --- request from App (device list / services / device actions) ---
  const lastKey = useRef<number | null>(null)
  useEffect(() => {
    if (!request || request.key === lastKey.current) return
    lastKey.current = request.key
    const targetTab = request.tab ?? 'files'
    void (async () => {
      const list = connections.length > 0 || !loading ? connections : await refresh()
      let match: SshConnection | undefined
      if (request.connectionId != null) match = list.find((c) => c.id === request.connectionId)
      if (!match && request.deviceId != null) match = list.find((c) => c.device_id === request.deviceId)
      if (!match && request.host) {
        const h = request.host.replace(/^ssh:\/\//, '').replace(/\/$/, '').split(':')[0]
        match = list.find((c) => (c.effective_host || c.host || c.resolved_host) === h)
      }
      if (match) {
        setSelectedId(match.id)
        if (targetTab === 'files') setInitialFilesConn(match.id)
        setTab(targetTab)
        onRequestHandled(request.key)
        return
      }
      if (request.createIfMissing !== false) {
        const prefill: ConnectionPrefill = {}
        if (request.deviceId != null) {
          const dev = devices.find((d) => d.id === request.deviceId)
          prefill.deviceId = request.deviceId
          if (dev) {
            prefill.host = dev.ip || ''
            prefill.name = dev.name || dev.hostname || ''
          } else {
            prefill.host = request.host ?? ''
          }
        } else if (request.host) {
          prefill.host = request.host
        }
        if (request.port) prefill.port = request.port
        setTab('connections')
        setDialog({ open: true, editing: null, prefill })
      }
      onRequestHandled(request.key)
    })()
  }, [request, connections, loading, refresh, devices, onRequestHandled])

  // Keep selection valid when the list changes.
  useEffect(() => {
    if (selectedId != null && !loading && !unsupported && !connections.some((c) => c.id === selectedId)) {
      setSelectedId(null)
    }
  }, [connections, selectedId, loading, unsupported])

  const openTerminal = useCallback((conn: SshConnection) => {
    setSelectedId(conn.id)
    setTab('terminal')
  }, [])
  const openFiles = useCallback((conn: SshConnection) => {
    setSelectedId(conn.id)
    setInitialFilesConn(conn.id)
    setTab('files')
  }, [])

  const submitConnection = useCallback(
    async (input: SshConnectionInput, editing: SshConnection | null, retried = false) => {
      try {
        if (editing) {
          const upd = await updateSshConnection(editing.id, input)
          setConnections((prev) => prev.map((c) => (c.id === editing.id ? upd : c)))
          onToast(`已更新连接「${upd.name}」`, 'success')
        } else {
          const created = await createSshConnection(input)
          setConnections((prev) => [...prev, created])
          onToast(`已创建连接「${created.name}」`, 'success')
          setSelectedId(created.id)
        }
        setDialog({ open: false, editing: null, prefill: null })
        void refresh()
      } catch (err) {
        // Vault locked (403/423): ask for the admin password, then retry once.
        if (!retried && err instanceof ApiError && err.status === 423) {
          const ok = await onLocked()
          if (ok) return submitConnection(input, editing, true)
        }
        throw err
      }
    },
    [onLocked, onToast, refresh],
  )

  const tabBtn = (k: SshTab, label: string, Icon: typeof TerminalIcon, count?: number) => {
    const active = tab === k
    return (
      <button
        key={k}
        type="button"
        role="tab"
        aria-selected={active}
        data-testid={`ssh-tab-${k}`}
        onClick={() => {
          if (k === 'terminal') setTermMounted(true)
          setTab(k)
        }}
        className={[
          'flex flex-1 items-center justify-center gap-1.5 rounded-xl px-2.5 py-1.5 text-[12px] font-medium transition-colors sm:flex-none sm:px-3 sm:text-[12.5px]',
          active
            ? 'bg-gradient-to-r from-cyan-400/20 to-blue-500/15 text-cyan-100 ring-1 ring-cyan-300/30'
            : 'text-slate-400 hover:bg-white/[0.04] hover:text-slate-200',
        ].join(' ')}
      >
        <Icon size={13} />
        {label}
        {k === 'terminal' && termStatus.status === 'connected' && termStatus.connId != null && (
          <span className="h-1.5 w-1.5 rounded-full bg-emerald-400 shadow-[0_0_6px_rgba(52,211,153,0.9)]" data-testid="ssh-terminal-live-dot" />
        )}
        {count != null && <span className="rounded-full bg-white/8 px-1.5 py-px text-[10px] text-slate-400">{count}</span>}
      </button>
    )
  }

  return (
    <div className="flex h-full min-h-0 flex-col gap-2 md:gap-3" data-testid="ssh-view">
      {/* Header card: on phones the title row + one action row (tabs + new); desktop single row */}
      <div className="glass flex shrink-0 flex-wrap items-center gap-x-2 gap-y-1.5 rounded-2xl px-2.5 py-2 sm:px-4 sm:py-2.5" data-testid="ssh-header">
        <div className="flex min-w-0 flex-1 items-center gap-2 sm:flex-none">
          <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-xl border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
            <TerminalIcon size={15} />
          </span>
          <div className="min-w-0">
            <div className="truncate text-[13.5px] font-semibold text-slate-100">SSH 远程管理</div>
            <div className="hidden truncate text-[10.5px] text-slate-500 sm:block">连接配置 · 交互终端 · 文件传输</div>
          </div>
        </div>
        <div className="order-3 flex w-full items-center gap-1 rounded-xl border border-white/8 bg-white/[0.02] p-0.5 sm:order-none sm:w-auto" role="tablist" aria-label="SSH 功能">
          {TAB_META.map((t) => tabBtn(t.key, t.label, t.icon, t.key === 'connections' ? connections.length : undefined))}
        </div>
        <div className="ml-auto flex shrink-0 items-center gap-1.5">
          <button
            type="button"
            onClick={() => setDialog({ open: true, editing: null, prefill: null })}
            disabled={unsupported}
            data-testid="ssh-new-connection"
            className="flex shrink-0 items-center gap-1.5 rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-2.5 py-1.5 text-[12px] font-semibold whitespace-nowrap text-slate-950 transition-opacity hover:opacity-90 disabled:opacity-40 sm:px-3"
          >
            <Plus size={13} /> 新建连接
          </button>
        </div>
      </div>

      {demo && (
        <div className="rounded-xl border border-amber-300/20 bg-amber-400/8 px-3 py-2 text-[11.5px] text-amber-200">
          演示模式：后端不可达，SSH 功能不可用。
        </div>
      )}

      <div className="min-h-0 flex-1 overflow-hidden">
        {tab === 'connections' && (
          <div className="h-full overflow-y-auto">
            <ConnectionsTab
              connections={connections}
              loading={loading}
              error={error}
              unsupported={unsupported}
              onRetry={() => {
                setLoading(true)
                void refresh()
              }}
              onCreate={() => setDialog({ open: true, editing: null, prefill: null })}
              onEdit={(conn) => setDialog({ open: true, editing: conn, prefill: null })}
              onOpenTerminal={openTerminal}
              onOpenFiles={openFiles}
              onDeleted={(id) => {
                setConnections((prev) => prev.filter((c) => c.id !== id))
                if (selectedId === id) setSelectedId(null)
              }}
              onConfirm={onConfirm}
              onToast={onToast}
              onLocked={onLocked}
              onNeedCred={(conn, purpose) => onNeedCred(conn, purpose)}
            />
          </div>
        )}

        {/* Terminal stays mounted once opened so switching tabs / pages keeps the SSH session alive. */}
        {(termMounted || tab === 'terminal') && (
          <div className={tab === 'terminal' ? 'flex h-full min-h-0 flex-col' : 'hidden'} data-testid="terminal-host">
            <TerminalTab
              connections={connections}
              devices={devices}
              selectedId={selectedId}
              onSelect={setSelectedId}
              unsupported={unsupported}
              onLocked={onLocked}
              onNeedCred={onNeedCred}
              onToast={onToast}
              active={tab === 'terminal'}
              onStatus={(status, connId) => setTermStatus({ status, connId })}
            />
          </div>
        )}

        {tab === 'files' && (
          <div className="flex h-full min-h-0 flex-col">
            <FilesTab
              key={initialFilesConn ?? 'files'}
              connections={connections}
              unsupported={unsupported}
              onLocked={onLocked}
              onNeedCred={onNeedCred}
              onToast={onToast}
              onConnectionsChanged={() => void refresh()}
              initialConnId={initialFilesConn}
            />
          </div>
        )}
      </div>

      {unsupported && tab !== 'connections' && (
        <div className="glass rounded-2xl p-3 text-[12px] text-amber-200" data-testid="ssh-unsupported">
          当前后端不支持 SSH（请更新后端）。已保存的连接配置可继续在“连接”页查看。
        </div>
      )}


      <ConnectionDialog
        open={dialog.open}
        editing={dialog.editing}
        devices={devices}
        prefill={dialog.prefill}
        onCancel={() => setDialog({ open: false, editing: null, prefill: null })}
        onSubmit={submitConnection}
      />

      {credPrompt && (
        <CredDialog
          conn={credPrompt.conn}
          purpose={credPrompt.purpose}
          initial={credPrompt.initial}
          onCancel={() => credPrompt.resolve(null)}
          onConfirm={(creds) => credPrompt.resolve(creds)}
        />
      )}

      {confirmPrompt && (
        <div
          className="fixed inset-0 z-[985] flex items-center justify-center bg-black/60 p-2 backdrop-blur-sm"
          role="dialog"
          aria-modal="true"
          data-testid="ssh-confirm-dialog"
        >
          <div className="glass-strong w-full max-w-[min(420px,calc(100vw-1rem))] rounded-2xl p-5">
            <div className="text-[14px] font-semibold text-slate-100">{confirmPrompt.title}</div>
            <div className="mt-2 text-[12.5px] leading-relaxed text-slate-300">{confirmPrompt.message}</div>
            <div className="mt-4 flex justify-end gap-2">
              <button
                type="button"
                className="rounded-xl border border-white/10 bg-white/[0.04] px-3 py-1.5 text-[12px] text-slate-200 hover:bg-white/[0.08]"
                onClick={() => confirmPrompt.resolve(false)}
                data-testid="ssh-confirm-cancel"
              >
                取消
              </button>
              <button
                type="button"
                className={[
                  'rounded-xl px-3 py-1.5 text-[12px] font-semibold',
                  confirmPrompt.danger
                    ? 'bg-rose-500/80 text-white hover:bg-rose-500'
                    : 'bg-gradient-to-r from-cyan-400 to-blue-500 text-slate-950 hover:opacity-90',
                ].join(' ')}
                onClick={() => confirmPrompt.resolve(true)}
                data-testid="ssh-confirm-ok"
              >
                {confirmPrompt.confirmLabel ?? '确定'}
              </button>
            </div>
          </div>
        </div>
      )}

      {unlock && (
        <LoginView
          mode="unlock"
          asDialog
          onCancel={() => unlock.resolve(false)}
          onDone={(status) => {
            void fetchAuthStatus().catch(() => undefined)
            if (status.unlocked) unlock.resolve(true)
            else unlock.resolve(false)
          }}
        />
      )}
    </div>
  )
}

/** Used by ConnectionsTab to delete then notify; kept here to avoid extra imports there. */
export async function deleteConnection(id: number): Promise<void> {
  await deleteSshConnection(id)
}

/** Check whether the current session is still authenticated (used by App on SSE drops). */
export async function checkStillAuthenticated(): Promise<boolean> {
  try {
    const st = await fetchAuthStatus()
    return st.authenticated
  } catch (err) {
    if (isNotImplemented(err)) return true
    return true
  }
}
