import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Terminal as XTerm } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { PlugZap, RefreshCw, Terminal as TerminalIcon, Unplug, X } from 'lucide-react'
import { ApiError } from '../../api/client'
import type { Device } from '../../api/types'
import {
  acceptSshHostKey,
  asHostKeyConflict,
  base64Utf8,
  prepareTerminal,
  terminalWsUrl,
  type HostKeyConflict,
  type SshConnection,
  type TempCreds,
} from '../../api/ssh'
import { FingerprintDialog } from './FingerprintDialog'

export type TermStatus = 'idle' | 'preparing' | 'connecting' | 'connected' | 'disconnected' | 'error'

interface TerminalTabProps {
  connections: SshConnection[]
  devices: Device[]
  /** Connection chosen in the terminal selector (controlled by SshView). */
  selectedId: number | null
  onSelect: (id: number | null) => void
  unsupported: boolean
  /** 423 locked → open unlock dialog; resolves true when unlocked. */
  onLocked: () => Promise<boolean>
  /** Ask for a one-shot credential for a connection without a saved secret. */
  onNeedCred: (conn: SshConnection, purpose: string, initial?: TempCreds | null) => Promise<TempCreds | null>
  onToast: (message: string, kind?: 'info' | 'success' | 'warn') => void
  /** Report terminal status changes (used to show a live dot on the SSH tab). */
  onStatus?: (status: TermStatus, connId: number | null) => void
  /** Controlled visibility: when false the terminal is hidden but kept alive (WS stays open). */
  active?: boolean
}

/** Decode a base64 string into bytes (terminal output comes as base64 of raw bytes). */
function base64ToBytes(b64: string): Uint8Array {
  const bin = atob(b64)
  const out = new Uint8Array(bin.length)
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i)
  return out
}

const STATUS_META: Record<TermStatus, { label: string; dot: string; text: string }> = {
  idle: { label: '未连接', dot: 'bg-slate-500', text: 'text-slate-400' },
  preparing: { label: '预检中…', dot: 'bg-amber-400 animate-pulse', text: 'text-amber-200' },
  connecting: { label: '连接中…', dot: 'bg-amber-400 animate-pulse', text: 'text-amber-200' },
  connected: { label: '已连接', dot: 'bg-emerald-400 shadow-[0_0_8px_rgba(52,211,153,0.9)]', text: 'text-emerald-300' },
  disconnected: { label: '已断开', dot: 'bg-slate-500', text: 'text-slate-400' },
  error: { label: '错误', dot: 'bg-rose-500', text: 'text-rose-300' },
}

export function TerminalTab({
  connections,
  devices,
  selectedId,
  onSelect,
  unsupported,
  onLocked,
  onNeedCred,
  onToast,
  onStatus,
  active = true,
}: TerminalTabProps) {
  const [status, setStatus] = useState<TermStatus>('idle')
  const [statusDetail, setStatusDetail] = useState<string>('')
  const [fpConflict, setFpConflict] = useState<{ conn: SshConnection; conflict: HostKeyConflict; busy: boolean } | null>(
    null,
  )

  const containerRef = useRef<HTMLDivElement>(null)
  const termRef = useRef<XTerm | null>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const sessionRef = useRef(0)
  const statusRef = useRef<TermStatus>('idle')
  statusRef.current = status
  const onStatusRef = useRef(onStatus)
  onStatusRef.current = onStatus
  useEffect(() => {
    onStatusRef.current?.(status, selectedId)
  }, [status, selectedId])
  /** One-shot creds kept in component memory only (cleared on unmount). */
  const credsRef = useRef<{ connId: number; creds: TempCreds } | null>(null)
  /** Remember the connection being opened so dialogs can retry. */
  const openingRef = useRef<{ conn: SshConnection; trust: boolean; creds?: TempCreds | null; useToken?: string | null } | null>(null)
  const lastSizeRef = useRef<{ cols: number; rows: number }>({ cols: 80, rows: 24 })

  const selected = useMemo(
    () => connections.find((c) => c.id === selectedId) ?? null,
    [connections, selectedId],
  )

  // --- xterm lifecycle (created once, disposed on unmount) ---
  useEffect(() => {
    const el = containerRef.current
    if (!el) return
    const term = new XTerm({
      cursorBlink: true,
      fontFamily: '"JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace',
      fontSize: 13,
      lineHeight: 1.15,
      scrollback: 5000,
      allowProposedApi: true,
      theme: {
        background: '#070b14',
        foreground: '#e2e8f0',
        cursor: '#67e8f9',
        cursorAccent: '#070b14',
        selectionBackground: 'rgba(103, 232, 249, 0.28)',
        black: '#0b1220',
        red: '#fb7185',
        green: '#34d399',
        yellow: '#fbbf24',
        blue: '#60a5fa',
        magenta: '#c084fc',
        cyan: '#67e8f9',
        white: '#e2e8f0',
        brightBlack: '#475569',
        brightRed: '#fda4af',
        brightGreen: '#6ee7b7',
        brightYellow: '#fde68a',
        brightBlue: '#93c5fd',
        brightMagenta: '#d8b4fe',
        brightCyan: '#a5f3fc',
        brightWhite: '#f8fafc',
      },
    })
    const fit = new FitAddon()
    term.loadAddon(fit)
    term.open(el)
    try {
      fit.fit()
    } catch {
      /* container may be zero-sized while hidden */
    }
    lastSizeRef.current = { cols: term.cols || 80, rows: term.rows || 24 }
    termRef.current = term
    fitRef.current = fit

    const dataDisposable = term.onData((data) => {
      const ws = wsRef.current
      if (ws && ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'data', data: base64Utf8(data) }))
      }
    })

    const sendResize = () => {
      try {
        fit.fit()
      } catch {
        /* ignore */
      }
      const cols = term.cols
      const rows = term.rows
      if (!cols || !rows) return
      const prev = lastSizeRef.current
      if (prev.cols === cols && prev.rows === rows) return
      lastSizeRef.current = { cols, rows }
      const ws = wsRef.current
      if (ws && ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'resize', cols, rows }))
      }
    }
    let ro: ResizeObserver | null = null
    if (typeof ResizeObserver !== 'undefined') {
      ro = new ResizeObserver(() => {
        window.requestAnimationFrame(sendResize)
      })
      ro.observe(el)
    }
    const onWinResize = () => window.requestAnimationFrame(sendResize)
    window.addEventListener('resize', onWinResize)

    return () => {
      window.removeEventListener('resize', onWinResize)
      ro?.disconnect()
      dataDisposable.dispose()
      try {
        const ws = wsRef.current
        if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type: 'close' }))
        ws?.close()
      } catch {
        /* ignore */
      }
      wsRef.current = null
      term.dispose()
      termRef.current = null
      fitRef.current = null
      credsRef.current = null
    }
  }, [])

  // The terminal lives in a hidden container while the user visits other tabs
  // / pages. When it becomes visible again, refit xterm and tell the remote
  // PTY the new size.
  useEffect(() => {
    if (!active) return
    const raf = window.requestAnimationFrame(() => {
      try {
        fitRef.current?.fit()
      } catch {
        /* ignore */
      }
      const t = termRef.current
      const ws = wsRef.current
      if (!t || !ws || ws.readyState !== WebSocket.OPEN) return
      const cols = t.cols
      const rows = t.rows
      if (!cols || !rows) return
      const prev = lastSizeRef.current
      if (prev.cols === cols && prev.rows === rows) return
      lastSizeRef.current = { cols, rows }
      ws.send(JSON.stringify({ type: 'resize', cols, rows }))
    })
    return () => window.cancelAnimationFrame(raf)
  }, [active])

  // --- connection lifecycle ---

  const closeSocket = useCallback((sendClose: boolean) => {
    const ws = wsRef.current
    wsRef.current = null
    if (!ws) return
    try {
      if (sendClose && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type: 'close' }))
      if (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING) ws.close()
    } catch {
      /* ignore */
    }
  }, [])

  const fail = useCallback(
    (session: number, message: string) => {
      if (session !== sessionRef.current) return
      setStatus('error')
      setStatusDetail(message)
      const term = termRef.current
      if (term) term.write(`\r\n\x1b[31m[连接错误] ${message}\x1b[0m\r\n`)
    },
    [],
  )

  /** Open the WebSocket with a connect token. */
  const openSocket = useCallback(
    (conn: SshConnection, token: string, session: number) => {
      closeSocket(false)
      setStatus('connecting')
      const term = termRef.current
      const size = {
        cols: term?.cols || lastSizeRef.current.cols,
        rows: term?.rows || lastSizeRef.current.rows,
      }
      lastSizeRef.current = size
      const url = terminalWsUrl(conn.id, token, size.cols, size.rows)
      let ws: WebSocket
      try {
        ws = new WebSocket(url)
      } catch (err) {
        fail(session, `无法建立终端 WebSocket：${err instanceof Error ? err.message : '未知错误'}`)
        return
      }
      wsRef.current = ws
      ws.onopen = () => {
        if (session !== sessionRef.current) return
        setStatusDetail('等待远端 Shell 就绪…')
      }
      ws.onmessage = (ev) => {
        if (session !== sessionRef.current) return
        let msg: { type?: string; data?: string; code?: number; reason?: string; error?: string }
        try {
          msg = JSON.parse(String(ev.data))
        } catch {
          return
        }
        if (!msg || typeof msg !== 'object') return
        switch (msg.type) {
          case 'ready': {
            setStatus('connected')
            setStatusDetail('')
            const t = termRef.current
            if (t) {
              t.focus()
              // Sync size once the session is up.
              try {
                fitRef.current?.fit()
              } catch {
                /* ignore */
              }
              const cols = t.cols
              const rows = t.rows
              lastSizeRef.current = { cols, rows }
              if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type: 'resize', cols, rows }))
            }
            break
          }
          case 'data': {
            if (typeof msg.data === 'string' && msg.data) {
              termRef.current?.write(base64ToBytes(msg.data))
            }
            break
          }
          case 'exit': {
            const code = msg.code ?? 0
            const reason = msg.reason ? `：${msg.reason}` : ''
            setStatus('disconnected')
            setStatusDetail(`远端进程已退出（code ${code}${reason}）`)
            termRef.current?.write(`\r\n\x1b[33m[会话结束] 退出码 ${code}${reason}\x1b[0m\r\n`)
            wsRef.current = null
            try {
              ws.close()
            } catch {
              /* ignore */
            }
            break
          }
          case 'error': {
            fail(session, msg.error || '终端错误')
            closeSocket(false)
            break
          }
          default:
            break
        }
      }
      ws.onerror = () => {
        if (session !== sessionRef.current || statusRef.current === 'error') return
        if (statusRef.current !== 'disconnected') {
          setStatus('error')
          setStatusDetail('WebSocket 连接出错（令牌可能已过期，请重连）')
        }
      }
      ws.onclose = () => {
        if (session !== sessionRef.current) return
        if (wsRef.current === ws) wsRef.current = null
        if (statusRef.current === 'connected' || statusRef.current === 'connecting') {
          setStatus('disconnected')
          setStatusDetail((d) => d || '连接已关闭')
        }
      }
    },
    [closeSocket, fail],
  )

  /** Run terminal/prepare (with 409 fingerprint / 423 unlock / 429 concurrency handling) then open WS. */
  const prepareAndConnect = useCallback(
    async (conn: SshConnection, trust: boolean, creds: TempCreds | null | undefined, forcePrepare = false) => {
      // Reuse the previous token within its 60s validity when reconnecting.
      const prev = openingRef.current
      if (!forcePrepare && prev?.useToken && prev.conn.id === conn.id) {
        openingRef.current = { ...prev, conn }
        openSocket(conn, prev.useToken, sessionRef.current)
        return
      }
      const session = sessionRef.current
      setStatus('preparing')
      setStatusDetail('')
      try {
        const term = termRef.current
        const res = await prepareTerminal(conn.id, {
          cols: term?.cols || lastSizeRef.current.cols,
          rows: term?.rows || lastSizeRef.current.rows,
          trust_host_key: trust || undefined,
          password: creds?.password,
          private_key: creds?.private_key,
          passphrase: creds?.passphrase,
        })
        if (session !== sessionRef.current) return
        openingRef.current = { conn, trust, creds, useToken: res.connect_token }
        openSocket(conn, res.connect_token, session)
      } catch (err) {
        if (session !== sessionRef.current) return
        const conflict = asHostKeyConflict(err)
        if (conflict) {
          setStatus('idle')
          setFpConflict({ conn, conflict, busy: false })
          return
        }
        if (err instanceof ApiError && err.status === 423) {
          setStatus('idle')
          const ok = await onLocked()
          if (ok && session === sessionRef.current) {
            void prepareAndConnect(conn, trust, creds, true)
          }
          return
        }
        if (err instanceof ApiError && err.status === 429) {
          fail(session, `终端并发已满（${err.message || '同时打开的终端过多'}），请关闭其他终端后重试`)
          return
        }
        if (err instanceof ApiError && err.status === 401) {
          fail(session, '未登录或令牌已过期，请刷新页面重新登录')
          return
        }
        fail(session, err instanceof Error ? err.message : '预检失败')
      }
    },
    [fail, onLocked, openSocket],
  )

  const startConnection = useCallback(
    async (conn: SshConnection, _opts: { fresh?: boolean } = {}) => {
      const session = ++sessionRef.current
      closeSocket(true)
      openingRef.current = null
      const term = termRef.current
      if (term) {
        term.reset()
        term.write(`\x1b[36m正在连接 ${conn.name} (${conn.username || '?'}@${conn.effective_host || conn.host || conn.resolved_host || '?'}:${conn.port})…\x1b[0m\r\n`)
      }
      setStatusDetail('')
      setStatus('preparing')

      // Unsaved credentials: ask once, remember in component memory for this connection.
      let creds: TempCreds | null = null
      if (!conn.has_secret) {
        if (credsRef.current && credsRef.current.connId === conn.id) {
          creds = credsRef.current.creds
        } else {
          creds = await onNeedCred(conn, `打开终端「${conn.name}」`)
          if (session !== sessionRef.current) return
          if (!creds) {
            setStatus('idle')
            if (term) term.reset()
            return
          }
          credsRef.current = { connId: conn.id, creds }
        }
      } else {
        credsRef.current = null
      }
      if (session !== sessionRef.current) return
      openingRef.current = { conn, trust: false, creds, useToken: null }
      await prepareAndConnect(conn, false, creds, true)
    },
    [closeSocket, onNeedCred, prepareAndConnect],
  )

  // Auto-start when the selection changes (and when the connections list first loads).
  const prevSelectedRef = useRef<number | null>(null)
  useEffect(() => {
    if (selectedId == null || !selected) return
    if (prevSelectedRef.current === selectedId && statusRef.current !== 'idle') return
    const changed = prevSelectedRef.current !== selectedId
    prevSelectedRef.current = selectedId
    if (changed || statusRef.current === 'idle') {
      void startConnection(selected)
    }
    // Only react to selection changes / connection appearance.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectedId, selected?.id, selected?.has_secret])

  const disconnect = useCallback(() => {
    sessionRef.current += 1
    closeSocket(true)
    openingRef.current = null
    setStatus('disconnected')
    setStatusDetail('已手动断开')
  }, [closeSocket])

  const reconnect = useCallback(() => {
    if (!selected) return
    const prev = openingRef.current
    if (prev && prev.conn.id === selected.id && prev.useToken) {
      // Same token is reusable within 60 seconds; fall back to a fresh prepare on failure.
      const session = ++sessionRef.current
      closeSocket(true)
      setStatusDetail('')
      openSocket(selected, prev.useToken, session)
    } else {
      void startConnection(selected, { fresh: true })
    }
  }, [closeSocket, openSocket, selected, startConnection])

  const acceptFingerprint = async () => {
    if (!fpConflict) return
    const { conn, conflict } = fpConflict
    const creds = credsRef.current?.connId === conn.id ? credsRef.current.creds : openingRef.current?.creds ?? null
    setFpConflict({ ...fpConflict, busy: true })
    try {
      if (conflict.code === 'host_key_mismatch') {
        // Mismatch: persist the new fingerprint first, then re-prepare.
        await acceptSshHostKey(conn.id, conflict.host_key_fingerprint)
        setFpConflict(null)
        sessionRef.current += 1
        const term = termRef.current
        if (term) {
          term.reset()
          term.write(`\x1b[36m已信任新指纹，正在重新连接 ${conn.name}…\x1b[0m\r\n`)
        }
        setStatus('preparing')
        openingRef.current = { conn, trust: true, creds, useToken: null }
        void prepareAndConnect(conn, true, creds, true)
      } else {
        // Untrusted: retry prepare with trust_host_key:true (the backend writes it back on success).
        setFpConflict(null)
        sessionRef.current += 1
        openingRef.current = { conn, trust: true, creds, useToken: null }
        void prepareAndConnect(conn, true, creds, true)
      }
    } catch (err) {
      if (err instanceof ApiError && err.status === 423) {
        setFpConflict(null)
        const ok = await onLocked()
        if (ok) void acceptFingerprint()
        return
      }
      setFpConflict({ ...fpConflict, busy: false })
      onToast(`信任指纹失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
      setStatus('error')
      setStatusDetail(err instanceof Error ? err.message : '信任指纹失败')
    }
  }

  const meta = STATUS_META[status]
  const hostLine = selected
    ? `${selected.username || '?'}@${selected.effective_host || selected.host || selected.resolved_host || '?'}:${selected.port}`
    : ''
  const deviceName = selected?.device_id != null ? devices.find((d) => d.id === selected.device_id)?.name : undefined

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3" data-testid="terminal-tab">
      {/* Toolbar */}
      <div className="glass flex shrink-0 flex-wrap items-center gap-2 rounded-2xl px-3 py-2.5 sm:px-3.5">
        <TerminalIcon size={15} className="shrink-0 text-cyan-300" />
        <select
          value={selectedId != null ? String(selectedId) : ''}
          onChange={(e) => onSelect(e.target.value ? Number(e.target.value) : null)}
          disabled={unsupported || connections.length === 0}
          aria-label="选择 SSH 连接"
          data-testid="terminal-connection-select"
          className="min-w-0 max-w-[240px] flex-1 rounded-xl border border-white/10 bg-ink-800 px-2.5 py-1.5 text-[12.5px] text-slate-200 outline-none focus:border-cyan-300/50 disabled:opacity-50 sm:flex-none sm:w-[240px]"
        >
          <option value="">选择连接…</option>
          {connections.map((c) => (
            <option key={c.id} value={String(c.id)}>
              {c.name}（{c.username || '?'}@{c.effective_host || c.host || c.resolved_host || '?'}:{c.port}）
            </option>
          ))}
        </select>

        <span
          className="inline-flex items-center gap-1.5 rounded-full border border-white/8 bg-white/[0.03] px-2.5 py-1 text-[11px] whitespace-nowrap"
          data-testid="terminal-status"
          data-status={status}
        >
          <span className={`h-1.5 w-1.5 rounded-full ${meta.dot}`} />
          <span className={meta.text}>{meta.label}</span>
        </span>

        {selected && (
          <span className="hidden min-w-0 truncate text-[11px] text-slate-500 md:inline" title={hostLine}>
            {selected.name}
            {deviceName ? ` · 设备 ${deviceName}` : ''} · <span className="font-mono">{hostLine}</span>
          </span>
        )}

        <div className="ml-auto flex items-center gap-1.5">
          <button
            type="button"
            onClick={reconnect}
            disabled={!selected || status === 'preparing' || status === 'connecting'}
            title="重连（60 秒内复用同一令牌，过期后自动重新预检）"
            data-testid="terminal-reconnect"
            className="flex items-center gap-1 rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-1.5 text-[11.5px] text-slate-200 transition-colors hover:border-cyan-300/40 hover:text-cyan-100 disabled:cursor-not-allowed disabled:opacity-45"
          >
            <RefreshCw size={12} /> 重连
          </button>
          <button
            type="button"
            onClick={disconnect}
            disabled={status !== 'connected' && status !== 'connecting' && status !== 'preparing'}
            title="断开终端"
            data-testid="terminal-disconnect"
            className="flex items-center gap-1 rounded-xl border border-rose-300/25 bg-rose-500/8 px-2.5 py-1.5 text-[11.5px] text-rose-200 transition-colors hover:bg-rose-500/15 disabled:cursor-not-allowed disabled:opacity-45"
          >
            <Unplug size={12} /> 断开
          </button>
        </div>
      </div>

      {/* Status detail strip */}
      {statusDetail && (
        <div
          className={[
            'flex shrink-0 items-start gap-2 rounded-xl border px-3 py-2 text-[11.5px] leading-relaxed',
            status === 'error'
              ? 'border-rose-300/30 bg-rose-500/12 text-rose-200'
              : status === 'disconnected'
                ? 'border-amber-300/25 bg-amber-400/10 text-amber-200'
                : 'border-cyan-300/20 bg-cyan-400/8 text-cyan-100',
          ].join(' ')}
          role="status"
          data-testid="terminal-detail"
        >
          <span className="min-w-0 flex-1 break-words">{statusDetail}</span>
          <button
            type="button"
            onClick={() => setStatusDetail('')}
            aria-label="关闭提示"
            className="shrink-0 rounded p-0.5 opacity-70 hover:opacity-100"
          >
            <X size={12} />
          </button>
        </div>
      )}

      {/* Terminal surface */}
      <div className="glass relative flex min-h-[200px] flex-1 flex-col overflow-hidden rounded-2xl sm:min-h-[280px]">
        <div
          ref={containerRef}
          className="min-h-0 flex-1 overflow-hidden p-1.5"
          data-testid="terminal-container"
          onClick={() => termRef.current?.focus()}
        />
        {!selected && (
          <div className="pointer-events-none absolute inset-0 flex items-center justify-center p-6">
            <div className="glass-strong pointer-events-auto flex max-w-[440px] flex-col items-center gap-3 rounded-2xl px-6 py-7 text-center">
              <div className="flex h-12 w-12 items-center justify-center rounded-full border border-cyan-300/25 bg-cyan-400/10 text-cyan-200">
                <PlugZap size={22} />
              </div>
              <div className="text-[14.5px] font-semibold text-slate-100">
                {unsupported
                  ? '当前后端不支持 SSH（请更新后端）'
                  : connections.length === 0
                    ? '还没有 SSH 连接'
                    : '选择一个 SSH 连接开始终端会话'}
              </div>
              <div className="text-[12px] leading-relaxed text-slate-400">
                {unsupported
                  ? '后端没有提供 /api/ssh 接口。更新后端并重启后即可使用终端与文件传输。'
                  : connections.length === 0
                    ? '请先到「连接」标签页新建 SSH 连接（可关联已发现的设备自动跟随 IP）。'
                    : '在上方下拉框中选择连接；未保存凭据的连接会先询问一次性密码或私钥。'}
              </div>
            </div>
          </div>
        )}
      </div>

      {fpConflict && (
        <FingerprintDialog
          target={`${fpConflict.conn.username || '?'}@${fpConflict.conn.effective_host || fpConflict.conn.host || fpConflict.conn.resolved_host || '?'}:${fpConflict.conn.port}（${fpConflict.conn.name}）`}
          conflict={fpConflict.conflict}
          busy={fpConflict.busy}
          onCancel={() => setFpConflict(null)}
          onAccept={() => void acceptFingerprint()}
        />
      )}
    </div>
  )
}
