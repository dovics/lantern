import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ArrowLeft,
  ArrowRight,
  Download,
  File as FileIcon,
  Folder,
  FolderPlus,
  HardDrive,
  Loader2,
  Pencil,
  RefreshCw,
  Server,
  Trash2,
  Upload,
  X,
} from 'lucide-react'
import { ApiError } from '../../api/client'
import {
  acceptSshHostKey,
  apiErrorCode,
  asHostKeyConflict,
  cancelTransfer,
  createTransfer,
  deleteFs,
  deleteTransfer,
  downloadFile,
  formatBytes,
  isAbortError,
  listFs,
  listTransfers,
  mkdirFs,
  renameFs,
  saveBlobToDisk,
  uploadFile,
  type CredRequestOptions,
  type FsEntry,
  type HostKeyConflict,
  type SshConnection,
  type SshTransfer,
  type SshTransferEvent,
  type TempCreds,
} from '../../api/ssh'
import { useSshTransferEvents } from '../../hooks/sshTransfer'
import { FingerprintDialog } from './FingerprintDialog'
import { TransfersBar } from './TransfersBar'
import { canDownloadEntry, formatMtime, joinPath, pathSegments } from './remoteUtils'

interface FilesTabProps {
  connections: SshConnection[]
  unsupported: boolean
  /** 423 locked → open unlock dialog; resolves true when unlocked. */
  onLocked: () => Promise<boolean>
  /** Ask for a one-shot credential for a connection without a saved secret. */
  onNeedCred: (conn: SshConnection, purpose: string, initial?: TempCreds | null) => Promise<TempCreds | null>
  onToast: (message: string, kind?: 'info' | 'success' | 'warn') => void
  /** Refresh the connection list after a host key was accepted. */
  onConnectionsChanged?: () => void
  /** Connection to start with in the right pane (from "打开文件" entries). */
  initialConnId?: number | null
}

type Location = { kind: 'local' } | { kind: 'remote'; connId: number }

interface PaneState {
  path: string
  entries: FsEntry[]
  loading: boolean
  error: string | null
  truncated: boolean
  /** Changes whenever the remote location or connection changes. */
  seq: number
}

const emptyPane = (): PaneState => ({ path: '', entries: [], loading: false, error: null, truncated: false, seq: 0 })

interface UploadJob {
  key: string
  name: string
  loaded: number
  total: number
  status: 'uploading' | 'done' | 'error' | 'canceled'
  error?: string
  abort?: () => void
}

interface DownloadJob {
  key: string
  name: string
  loaded: number
  total: number
  status: 'downloading' | 'done' | 'error' | 'canceled'
  error?: string
  abort?: AbortController
}

interface FpPrompt {
  conn: SshConnection
  conflict: HostKeyConflict
  busy: boolean
  accept: () => void
  cancel: () => void
}

const iconBtn =
  'flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-white/8 bg-white/[0.03] text-slate-400 transition-colors hover:border-cyan-300/40 hover:text-cyan-100 disabled:cursor-not-allowed disabled:opacity-40'
const actionBtn =
  'flex items-center gap-1.5 rounded-xl border border-white/10 bg-white/[0.04] px-2.5 py-1.5 text-[11.5px] text-slate-200 transition-colors hover:border-cyan-300/40 hover:text-cyan-100 disabled:cursor-not-allowed disabled:opacity-40'

/** Two-pane file manager: browser (local) ↔ device and device ↔ device. */
export function FilesTab({
  connections,
  unsupported,
  onLocked,
  onNeedCred,
  onToast,
  onConnectionsChanged,
  initialConnId,
}: FilesTabProps) {
  const [leftLoc, setLeftLoc] = useState<Location>({ kind: 'local' })
  const [rightLoc, setRightLoc] = useState<Location>(() =>
    initialConnId != null ? { kind: 'remote', connId: initialConnId } : { kind: 'local' },
  )
  const [leftPane, setLeftPane] = useState<PaneState>(emptyPane)
  const [rightPane, setRightPane] = useState<PaneState>(emptyPane)
  const [leftSel, setLeftSel] = useState<Set<string>>(new Set())
  const [rightSel, setRightSel] = useState<Set<string>>(new Set())
  const [localFiles, setLocalFiles] = useState<File[]>([])
  const [transfers, setTransfers] = useState<SshTransfer[]>([])
  const [uploads, setUploads] = useState<UploadJob[]>([])
  const [downloads, setDownloads] = useState<DownloadJob[]>([])
  const [fp, setFp] = useState<FpPrompt | null>(null)

  const connById = useMemo(() => new Map(connections.map((c) => [c.id, c])), [connections])
  // One-shot temp creds kept only in component memory, keyed by connection id.
  const credsRef = useRef<Map<number, TempCreds>>(new Map())
  // Connections whose host key was trusted in this session (send trust_host_key=1).
  const trustRef = useRef<Set<number>>(new Set())
  const fpResolver = useRef<((ok: boolean) => void) | null>(null)

  // --- transfer list + SSE ---
  const refreshTransfers = useCallback(async () => {
    try {
      setTransfers(await listTransfers(20))
    } catch {
      /* older backend / offline: leave as is */
    }
  }, [])
  useEffect(() => {
    if (!unsupported) void refreshTransfers()
  }, [unsupported, refreshTransfers])

  const onTransferEvent = useCallback(
    (ev: SshTransferEvent) => {
      let known = false
      setTransfers((prev) => {
        const idx = prev.findIndex((t) => t.id === ev.transfer_id)
        if (idx < 0) return prev
        known = true
        const cur = prev[idx]
        const next: SshTransfer = {
          ...cur,
          status: ev.status,
          error: ev.error ?? cur.error,
          total_bytes: ev.total_bytes ?? cur.total_bytes,
          transferred_bytes: ev.transferred_bytes ?? cur.transferred_bytes,
          finished_at: ev.finished_at ?? cur.finished_at,
        }
        const out = [...prev]
        out[idx] = next
        return out
      })
      if (!known) void refreshTransfers()
    },
    [refreshTransfers],
  )
  useSshTransferEvents(onTransferEvent)

  // --- host key + transient credential helpers ---
  const askFingerprint = useCallback((conn: SshConnection, conflict: HostKeyConflict): Promise<boolean> => {
    return new Promise((resolve) => {
      fpResolver.current = resolve
      setFp({
        conn,
        conflict,
        busy: false,
        accept: () => {
          fpResolver.current = null
          setFp(null)
          resolve(true)
        },
        cancel: () => {
          fpResolver.current = null
          setFp(null)
          resolve(false)
        },
      })
    })
  }, [])

  /** Run one remote call, transparently handling 423 lock, 409 host key, 429. */
  const runRemote = useCallback(
    async <T,>(connId: number, purpose: string, fn: (opts: CredRequestOptions) => Promise<T>): Promise<T | null> => {
      const conn = connById.get(connId)
      if (!conn) {
        onToast('连接不存在（可能已被删除）', 'warn')
        return null
      }
      let temp = credsRef.current.get(connId) ?? null
      if (!conn.has_secret && !temp) {
        const got = await onNeedCred(conn, purpose)
        if (!got) return null
        temp = got
        credsRef.current.set(connId, got)
      }
      for (let attempt = 0; attempt < 4; attempt++) {
        const opts: CredRequestOptions = {
          temp,
          trustHostKey: trustRef.current.has(connId) || undefined,
        }
        try {
          return await fn(opts)
        } catch (err) {
          if (isAbortError(err)) return null
          const conflict = asHostKeyConflict(err)
          if (conflict) {
            const ok = await askFingerprint(conn, conflict)
            if (!ok) return null
            if (conflict.code === 'host_key_mismatch') {
              try {
                await acceptSshHostKey(connId, conflict.host_key_fingerprint)
              } catch (e) {
                onToast(`信任新指纹失败：${e instanceof Error ? e.message : '未知错误'}`, 'warn')
                return null
              }
            }
            trustRef.current.add(connId)
            onConnectionsChanged?.()
            continue
          }
          if (err instanceof ApiError && err.status === 423) {
            const unlocked = await onLocked()
            if (!unlocked) return null
            continue
          }
          if (err instanceof ApiError && err.status === 401) {
            onToast('未登录或会话已过期，请重新登录', 'warn')
            return null
          }
          onToast(err instanceof Error ? err.message : '操作失败', 'warn')
          return null
        }
      }
      return null
    },
    [connById, askFingerprint, onConnectionsChanged, onLocked, onNeedCred, onToast],
  )

  // --- directory loading per side ---
  const loadPane = useCallback(
    async (side: 'left' | 'right', connId: number, path: string) => {
      const setPane = side === 'left' ? setLeftPane : setRightPane
      const setSel = side === 'left' ? setLeftSel : setRightSel
      setPane((p) => ({ ...p, path, loading: true, error: null, seq: p.seq + 1 }))
      const mine = (side === 'left' ? leftPaneRef : rightPaneRef).current.seq + 1
      const res = await runRemote(connId, '浏览文件', (opts) => listFs(connId, path, opts))
      if ((side === 'left' ? leftPaneRef : rightPaneRef).current.seq !== mine) return
      if (!res) {
        setPane((p) => ({ ...p, loading: false, error: p.error ?? '读取失败' }))
        return
      }
      setPane({ path: res.path || path || '/', entries: res.entries, loading: false, error: null, truncated: Boolean(res.truncated), seq: mine })
      setSel(new Set())
    },
    [runRemote],
  )
  const leftPaneRef = useRef(leftPane)
  const rightPaneRef = useRef(rightPane)
  leftPaneRef.current = leftPane
  rightPaneRef.current = rightPane

  // React to location changes: entering a remote location loads its directory.
  const loadSeq = useRef(0)
  useEffect(() => {
    if (leftLoc.kind !== 'remote') return
    const seq = ++loadSeq.current
    const connId = leftLoc.connId
    // Slight defer so two panes switching at once both load.
    void Promise.resolve().then(() => {
      if (loadSeq.current >= seq) void loadPane('left', connId, '')
    })
    // load once per location change, not on every pane update
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [leftLoc])
  useEffect(() => {
    if (rightLoc.kind !== 'remote') return
    const seq = ++loadSeq.current
    const connId = rightLoc.connId
    void Promise.resolve().then(() => {
      if (loadSeq.current >= seq) void loadPane('right', connId, '')
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [rightLoc])

  useEffect(() => {
    if (initialConnId != null && connById.has(initialConnId)) {
      setRightLoc((cur) => (cur.kind === 'local' ? { kind: 'remote', connId: initialConnId } : cur))
    }
  }, [initialConnId, connById])

  // --- remote side actions ---
  const startUpload = useCallback(
    (files: File[], dstConnId: number) => {
      const conn = connById.get(dstConnId)
      if (!conn || files.length === 0) return
      const baseDir = rightPaneRef.current.path
      for (const file of files) {
        const key = `${Date.now()}-${Math.random().toString(36).slice(2)}-${file.name}`
        setUploads((prev) => [...prev, { key, name: file.name, loaded: 0, total: file.size, status: 'uploading' }])
        const doUpload = async () => {
          const connFresh = connById.get(dstConnId) ?? conn
          let temp = credsRef.current.get(dstConnId) ?? null
          if (!connFresh.has_secret && !temp) {
            const got = await onNeedCred(connFresh, `上传文件到「${connFresh.name}」`)
            if (!got) {
              setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, status: 'canceled', error: '未提供凭据' } : u)))
              return
            }
            temp = got
            credsRef.current.set(dstConnId, got)
          }
          const tryUpload = async (overwrite: boolean): Promise<void> => {
            const opts = {
              overwrite,
              trustHostKey: trustRef.current.has(dstConnId) || undefined,
              temp,
              onProgress: (loaded: number, total: number) => {
                setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, loaded, total: total || u.total } : u)))
              },
            }
            const { promise, abort } = uploadFile(dstConnId, baseDir, file, opts)
            setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, abort } : u)))
            await promise
          }
          for (let attempt = 0; attempt < 4; attempt++) {
            try {
              await tryUpload(false)
              setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, status: 'done', loaded: file.size, total: file.size } : u)))
              void loadPane('right', dstConnId, baseDir)
              return
            } catch (err) {
              if (isAbortError(err)) {
                setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, status: 'canceled', error: '已取消' } : u)))
                return
              }
              const conflict = asHostKeyConflict(err)
              if (conflict) {
                const ok = await askFingerprint(connFresh, conflict)
                if (!ok) {
                  setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, status: 'canceled', error: '未信任主机' } : u)))
                  return
                }
                if (conflict.code === 'host_key_mismatch') {
                  try {
                    await acceptSshHostKey(dstConnId, conflict.host_key_fingerprint)
                  } catch {
                    setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, status: 'error', error: '信任指纹失败' } : u)))
                    return
                  }
                }
                trustRef.current.add(dstConnId)
                onConnectionsChanged?.()
                continue
              }
              if (err instanceof ApiError && err.status === 423) {
                const unlocked = await onLocked()
                if (unlocked) continue
                setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, status: 'canceled', error: '凭据已锁定' } : u)))
                return
              }
              if (err instanceof ApiError && err.status === 409 && apiErrorCode(err) === 'exists') {
                if (attempt < 3 && window.confirm(`目标已存在同名文件「${file.name}」，是否覆盖？`)) {
                  try {
                    await tryUpload(true)
                    setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, status: 'done', loaded: file.size, total: file.size } : u)))
                    void loadPane('right', dstConnId, baseDir)
                  } catch (e2) {
                    setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, status: 'error', error: e2 instanceof Error ? e2.message : '上传失败' } : u)))
                  }
                  return
                }
                setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, status: 'error', error: '目标已存在' } : u)))
                return
              }
              setUploads((prev) => prev.map((u) => (u.key === key ? { ...u, status: 'error', error: err instanceof Error ? err.message : '上传失败' } : u)))
              return
            }
          }
        }
        void doUpload()
      }
    },
    [askFingerprint, connById, loadPane, onConnectionsChanged, onLocked, onNeedCred],
  )

  const startDownload = useCallback(
    (connId: number, fullPath: string, name: string) => {
      const key = `${Date.now()}-${Math.random().toString(36).slice(2)}-${name}`
      const ctrl = new AbortController()
      setDownloads((prev) => [...prev, { key, name, loaded: 0, total: 0, status: 'downloading', abort: ctrl }])
      void (async () => {
        try {
          const res = await runRemote(connId, '下载文件', (opts) =>
            downloadFile(connId, fullPath, {
              ...opts,
              signal: ctrl.signal,
              onProgress: (loaded, total) => {
                setDownloads((prev) => prev.map((d) => (d.key === key ? { ...d, loaded, total } : d)))
              },
            }),
          )
          if (!res) {
            setDownloads((prev) => prev.map((d) => (d.key === key ? { ...d, status: 'error', error: '下载失败' } : d)))
            return
          }
          saveBlobToDisk(res.blob, res.filename || name)
          setDownloads((prev) => prev.map((d) => (d.key === key ? { ...d, status: 'done', loaded: res.size, total: res.size || d.total } : d)))
        } catch (err) {
          const canceled = isAbortError(err)
          setDownloads((prev) => prev.map((d) => (d.key === key ? { ...d, status: canceled ? 'canceled' : 'error', error: canceled ? '已取消' : err instanceof Error ? err.message : '下载失败' } : d)))
        }
      })()
    },
    [runRemote],
  )

  const startTransfer = useCallback(
    async (srcConnId: number, dstConnId: number, srcPaths: string[], dstDir: string, mode: 'copy' | 'move') => {
      const src = connById.get(srcConnId)
      const dst = connById.get(dstConnId)
      if (!src || !dst) return
      if (!src.has_secret || !dst.has_secret) {
        onToast('设备间传输需要两边都保存有凭据的连接', 'warn')
        return
      }
      let started = 0
      for (const srcPath of srcPaths) {
        const base = srcPath.split('/').filter(Boolean).pop() || ''
        const dstPath = mode === 'move' && srcConnId === dstConnId ? srcPath : joinPath(dstDir || '/', base)
        try {
          await createTransfer({
            src_connection_id: srcConnId,
            src_path: srcPath,
            dst_connection_id: dstConnId,
            dst_path: dstPath,
            mode,
            trust_src_host_key: trustRef.current.has(srcConnId) || undefined,
            trust_dst_host_key: trustRef.current.has(dstConnId) || undefined,
          })
          started++
        } catch (err) {
          const conflict = asHostKeyConflict(err)
          if (conflict) {
            const which = conflict.code ? (srcPath.includes('') ? srcConnId : srcConnId) : srcConnId
            void which
            const ok = await askFingerprint(src, conflict)
            if (ok) {
              onToast('请信任主机指纹后重新点击复制/移动', 'info')
            }
            break
          }
          onToast(`启动${mode === 'copy' ? '复制' : '移动'}失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn')
          break
        }
      }
      if (started > 0) onToast(`已开始 ${started} 个${mode === 'copy' ? '复制' : '移动'}任务`, 'info')
      void refreshTransfers()
    },
    [askFingerprint, connById, onToast, refreshTransfers],
  )

  const makeMkdir = useCallback(
    async (connId: number, dirPath: string) => {
      const name = window.prompt('新建文件夹名称')
      if (!name || !name.trim() || name.includes('/')) return
      const created = await runRemote(connId, '新建文件夹', (opts) => mkdirFs(connId, dirPath || '/', name.trim(), opts))
      if (created != null) void loadPane(dirPath === leftPaneRef.current.path ? 'left' : 'right', connId, dirPath || '/')
    },
    [loadPane, runRemote],
  )

  const makeRename = useCallback(
    async (side: 'left' | 'right', connId: number, entry: FsEntry) => {
      const pane = side === 'left' ? leftPaneRef.current : rightPaneRef.current
      const full = joinPath(pane.path || '/', entry.name)
      const to = window.prompt('重命名为', entry.name)
      if (!to || !to.trim() || to === entry.name || to.includes('/')) return
      const dst = joinPath(pane.path || '/', to.trim())
      const ok = await runRemote(connId, '重命名', (opts) => renameFs(connId, full, dst, opts))
      if (ok !== null) {
        setLeftSel(new Set())
        setRightSel(new Set())
        void loadPane(side, connId, pane.path || '/')
      }
    },
    [loadPane, runRemote],
  )

  const makeDelete = useCallback(
    async (side: 'left' | 'right', connId: number, entry: FsEntry) => {
      const pane = side === 'left' ? leftPaneRef.current : rightPaneRef.current
      const full = joinPath(pane.path || '/', entry.name)
      if (!window.confirm(`确认删除${entry.is_dir ? '目录' : '文件'}「${entry.name}」吗？${entry.is_dir ? '（目录会递归删除）' : ''}`)) return
      const ok = await runRemote(connId, '删除', (opts) => deleteFs(connId, [full], entry.is_dir, opts).then(() => true))
      if (ok) void loadPane(side, connId, pane.path || '/')
    },
    [loadPane, runRemote],
  )

  const switchSide = useCallback(
    (side: 'left' | 'right', loc: Location) => {
      const setSel = side === 'left' ? setLeftSel : setRightSel
      const setLoc = side === 'left' ? setLeftLoc : setRightLoc
      setSel(new Set())
      if (loc.kind === 'local') {
        const setPane = side === 'left' ? setLeftPane : setRightPane
        setPane(emptyPane())
      }
      setLoc(loc)
    },
    [],
  )

  // --- render helpers ---
  const renderLocationSelect = (side: 'left' | 'right', loc: Location) => (
    <select
      value={loc.kind === 'local' ? 'local' : String(loc.connId)}
      onChange={(e) => {
        const v = e.target.value
        if (v === 'local') switchSide(side, { kind: 'local' })
        else switchSide(side, { kind: 'remote', connId: Number(v) })
      }}
      aria-label={`${side === 'left' ? '左侧' : '右侧'}位置`}
      data-testid={`files-location-${side}`}
      className="min-w-0 max-w-[200px] flex-1 rounded-xl border border-white/10 bg-ink-800 px-2.5 py-1.5 text-[12px] text-slate-200 outline-none focus:border-cyan-300/50 sm:flex-none"
    >
      <option value="local">本机（浏览器）</option>
      {connections.map((c) => (
        <option key={c.id} value={String(c.id)}>
          {c.name}（{c.username || '?'}@{c.effective_host || c.host || c.resolved_host || '?'}）
        </option>
      ))}
    </select>
  )

  const renderPane = (
    side: 'left' | 'right',
    loc: Location,
    pane: PaneState,
    sel: Set<string>,
    setSel: (s: Set<string>) => void,
    otherLoc: Location,
    otherPane: PaneState,
  ) => {
    const conn = loc.kind === 'remote' ? connById.get(loc.connId) : undefined
    const segs = pathSegments(pane.path || '/')
    const otherRemote = otherLoc.kind === 'remote' ? connById.get(otherLoc.connId) : undefined
    const otherSide = side === 'left' ? 'right' : 'left'

    const head = (
      <div className="flex shrink-0 items-center gap-1.5 border-b border-white/8 px-2.5 py-2">
        <span className="flex items-center gap-1 text-[11px] font-semibold text-slate-400">
          {side === 'left' ? '左侧' : '右侧'}
        </span>
        {renderLocationSelect(side, loc)}
        {loc.kind === 'remote' && (
          <>
            <button type="button" className={iconBtn} title="刷新" data-testid={`files-refresh-${side}`} onClick={() => conn && void loadPane(side, conn.id, pane.path)}>
              <RefreshCw size={12} className={pane.loading ? 'animate-spin' : ''} />
            </button>
            <button type="button" className={iconBtn} title="新建文件夹" data-testid={`files-mkdir-${side}`} onClick={() => conn && void makeMkdir(conn.id, pane.path)}>
              <FolderPlus size={12} />
            </button>
          </>
        )}
      </div>
    )

    let body: React.ReactNode
    if (loc.kind === 'local') {
      const otherDir = otherRemote ? otherPane.path : ''
      body = (
        <div className="flex min-h-0 flex-1 flex-col gap-2 p-2.5">
          <div className="flex flex-wrap items-center gap-1.5">
            <label className={actionBtn + ' cursor-pointer'}>
              <Upload size={12} /> 选择文件
              <input
                type="file"
                multiple
                className="hidden"
                data-testid={`files-local-input-${side}`}
                onChange={(e) => {
                  const picked = Array.from(e.target.files ?? [])
                  if (picked.length > 0) setLocalFiles((prev) => [...prev, ...picked])
                  e.target.value = ''
                }}
              />
            </label>
            {localFiles.length > 0 && (
              <>
                <button
                  type="button"
                  className={actionBtn}
                  data-testid={`files-upload-${side}`}
                  disabled={!otherRemote}
                  title={otherRemote ? `上传到 ${otherRemote.name}` : '请把另一侧切换到远程连接'}
                  onClick={() => {
                    if (otherRemote) startUpload(localFiles, otherRemote.id)
                  }}
                >
                  <Upload size={12} /> 上传到{otherSide === 'left' ? '左侧' : '右侧'}
                </button>
                <button type="button" className={iconBtn} title="清空已选文件" onClick={() => setLocalFiles([])}>
                  <X size={12} />
                </button>
              </>
            )}
          </div>
          {localFiles.length === 0 ? (
            <div className="flex flex-1 flex-col items-center justify-center gap-2 py-6 text-center text-[12px] text-slate-500">
              <HardDrive size={20} className="text-slate-600" />
              从电脑选择要上传的文件（可多选）
              <span className="text-[11px] text-slate-600">{otherRemote ? `上传到 ${otherRemote.name}${otherDir ? ` · ${otherDir}` : ''}` : '另一侧选择远程连接后可上传'}</span>
            </div>
          ) : (
            <ul className="min-h-0 flex-1 overflow-y-auto" data-testid={`files-local-list-${side}`}>
              {localFiles.map((f, i) => (
                <li key={`${f.name}-${f.size}-${i}`} className="flex items-center gap-2 rounded-lg px-2 py-1.5 text-[12px] text-slate-300 hover:bg-white/[0.04]">
                  <FileIcon size={13} className="shrink-0 text-slate-400" />
                  <span className="min-w-0 flex-1 truncate" title={f.name}>{f.name}</span>
                  <span className="shrink-0 font-mono text-[10.5px] text-slate-500">{formatBytes(f.size)}</span>
                  <button type="button" className={iconBtn} title="移除" onClick={() => setLocalFiles((prev) => prev.filter((_, j) => j !== i))}>
                    <X size={12} />
                  </button>
                </li>
              ))}
            </ul>
          )}
        </div>
      )
    } else if (!conn) {
      body = <div className="flex flex-1 items-center justify-center p-6 text-[12px] text-slate-500">连接不存在（可能已被删除）</div>
    } else {
      const entries = pane.entries
      body = (
        <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
          {pane.error && (
            <div className="mx-2.5 mt-2 rounded-xl border border-rose-300/25 bg-rose-500/10 px-3 py-2 text-[11.5px] text-rose-200" data-testid={`files-error-${side}`}>
              {pane.error}
            </div>
          )}
          {pane.truncated && (
            <div className="mx-2.5 mt-2 rounded-xl border border-amber-300/20 bg-amber-400/8 px-3 py-1.5 text-[11px] text-amber-200">条目太多，列表已截断</div>
          )}
          <div className="min-h-0 flex-1 overflow-y-auto p-1.5" data-testid={`files-list-${side}`}>
            {pane.loading && entries.length === 0 && (
              <div className="flex items-center justify-center gap-2 py-8 text-[12px] text-slate-500">
                <Loader2 size={14} className="animate-spin" /> 读取目录…
              </div>
            )}
            {!pane.loading && entries.length === 0 && !pane.error && (
              <div className="py-8 text-center text-[11.5px] text-slate-500">空目录</div>
            )}
            <ul className="flex flex-col gap-0.5">
              {entries.map((entry) => {
                const full = joinPath(pane.path || '/', entry.name)
                const checked = sel.has(full)
                return (
                  <li
                    key={entry.name}
                    className={[
                      'group flex items-center gap-1.5 rounded-lg px-2 py-1.5 text-[12px] transition-colors',
                      checked ? 'bg-cyan-400/12' : 'hover:bg-white/[0.04]',
                    ].join(' ')}
                    data-testid={`files-entry-${side}`}
                    data-name={entry.name}
                    data-dir={entry.is_dir ? '1' : '0'}
                  >
                    <input
                      type="checkbox"
                      className="h-3.5 w-3.5 shrink-0 accent-cyan-400"
                      checked={checked}
                      onChange={(e) => {
                        const next = new Set(sel)
                        if (e.target.checked) next.add(full)
                        else next.delete(full)
                        setSel(next)
                      }}
                      aria-label={`选择 ${entry.name}`}
                    />
                    {entry.is_dir ? (
                      <button
                        type="button"
                        className="flex min-w-0 flex-1 items-center gap-1.5 text-left text-slate-200 hover:text-cyan-100"
                        onClick={() => void loadPane(side, conn.id, full)}
                        title={full}
                      >
                        <Folder size={13} className="shrink-0 text-amber-300" />
                        <span className="min-w-0 flex-1 truncate">{entry.name}</span>
                      </button>
                    ) : (
                      <span className="flex min-w-0 flex-1 items-center gap-1.5 text-slate-300" title={full}>
                        <FileIcon size={13} className="shrink-0 text-slate-400" />
                        <span className="min-w-0 flex-1 truncate">{entry.name}</span>
                      </span>
                    )}
                    <span className="hidden shrink-0 font-mono text-[10.5px] text-slate-500 sm:inline">
                      {entry.is_dir ? '—' : formatBytes(entry.size)}
                    </span>
                    <span className="hidden shrink-0 font-mono text-[10.5px] text-slate-600 lg:inline">{formatMtime(entry.mtime)}</span>
                    <span className="flex shrink-0 items-center gap-0.5">
                      {canDownloadEntry(entry) && (
                        <button
                          type="button"
                          className={iconBtn}
                          title="下载到浏览器"
                          data-testid={`files-download-${side}`}
                          onClick={() => startDownload(conn.id, full, entry.name)}
                        >
                          <Download size={12} />
                        </button>
                      )}
                      <button
                        type="button"
                        className={iconBtn}
                        title={entry.is_dir ? '复制目录到另一侧' : '复制文件到另一侧'}
                        data-testid={`files-copy-${side}`}
                        disabled={!otherRemote || otherRemote.id === conn.id || !conn.has_secret || !otherRemote.has_secret}
                        onClick={() => {
                          if (otherRemote) void startTransfer(conn.id, otherRemote.id, [full], otherPane.path || '/', 'copy')
                        }}
                      >
                        <ArrowRight size={12} className={side === 'right' ? 'scale-x-[-1]' : ''} />
                      </button>
                      <button type="button" className={iconBtn} title="重命名" onClick={() => void makeRename(side, conn.id, entry)}>
                        <Pencil size={12} />
                      </button>
                      <button
                        type="button"
                        className={iconBtn + ' hover:!border-rose-300/40 hover:!text-rose-300'}
                        title="删除"
                        onClick={() => void makeDelete(side, conn.id, entry)}
                      >
                        <Trash2 size={12} />
                      </button>
                    </span>
                  </li>
                )
              })}
            </ul>
          </div>
          {sel.size > 0 && (
            <div className="flex flex-wrap items-center gap-1.5 border-t border-white/8 px-2.5 py-2" data-testid={`files-selection-${side}`}>
              <span className="text-[11px] text-slate-400">已选 {sel.size} 项</span>
              <button
                type="button"
                className={actionBtn}
                data-testid={`files-copy-selected-${side}`}
                disabled={!otherRemote || otherRemote.id === conn.id || !conn.has_secret || !otherRemote.has_secret}
                title={otherRemote && otherRemote.id !== conn.id ? (otherRemote.has_secret ? `复制到 ${otherRemote.name}` : '目标连接未保存凭据') : '另一侧请选择另一台设备的远程连接'}
                onClick={() => {
                  if (otherRemote) void startTransfer(conn.id, otherRemote.id, Array.from(sel), otherPane.path || '/', 'copy')
                }}
              >
                <ArrowRight size={12} className={side === 'right' ? 'scale-x-[-1]' : ''} /> 复制到另一侧
              </button>
              <button
                type="button"
                className={actionBtn}
                data-testid={`files-move-selected-${side}`}
                disabled={!otherRemote || otherRemote.id === conn.id || !conn.has_secret || !otherRemote.has_secret}
                onClick={() => {
                  if (otherRemote) void startTransfer(conn.id, otherRemote.id, Array.from(sel), otherPane.path || '/', 'move')
                }}
              >
                <ArrowLeft size={12} className={side === 'right' ? 'scale-x-[-1]' : ''} /> 移动到另一侧
              </button>
              <button type="button" className={iconBtn} title="取消选择" onClick={() => setSel(new Set())}>
                <X size={12} />
              </button>
            </div>
          )}
        </div>
      )
    }

    return (
      <section className="glass flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-2xl md:min-h-[220px]" data-testid={`files-pane-${side}`}>
        {head}
        {loc.kind === 'remote' && conn && (
          <div className="flex shrink-0 items-center gap-1 overflow-x-auto border-b border-white/6 px-2.5 py-1.5 text-[11px] text-slate-400 no-scrollbar" data-testid={`files-breadcrumb-${side}`}>
            <button type="button" className="shrink-0 rounded px-1 py-0.5 hover:bg-white/8 hover:text-cyan-100" onClick={() => void loadPane(side, conn.id, '/')}>
              /
            </button>
            {segs.map((seg, i) => {
              const target = '/' + segs.slice(0, i + 1).join('/')
              return (
                <span key={target} className="flex shrink-0 items-center gap-1">
                  <span className="text-slate-600">›</span>
                  <button
                    type="button"
                    className="max-w-[160px] truncate rounded px-1 py-0.5 hover:bg-white/8 hover:text-cyan-100"
                    onClick={() => void loadPane(side, conn.id, target)}
                    title={target}
                  >
                    {seg}
                  </button>
                </span>
              )
            })}
          </div>
        )}
        {body}
      </section>
    )
  }

  const onTransferCancel = useCallback(
    (id: number) => {
      void cancelTransfer(id)
        .then(() => refreshTransfers())
        .catch((err) => onToast(`取消失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn'))
    },
    [onToast, refreshTransfers],
  )
  const onTransferClear = useCallback(
    (id: number) => {
      void deleteTransfer(id)
        .then(() => setTransfers((prev) => prev.filter((t) => t.id !== id)))
        .catch((err) => onToast(`清除失败：${err instanceof Error ? err.message : '未知错误'}`, 'warn'))
    },
    [onToast],
  )

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3" data-testid="files-tab">
      {unsupported && (
        <div className="glass rounded-2xl p-4 text-[12.5px] text-amber-200" data-testid="files-unsupported">
          当前后端不支持 SSH 文件传输（请更新后端）。连接管理仍可查看已保存的配置。
        </div>
      )}

      {fp && (
        <FingerprintDialog
          target={`${fp.conn.username || '?'}@${fp.conn.effective_host || fp.conn.host || fp.conn.resolved_host || '?'}:${fp.conn.port}`}
          conflict={fp.conflict}
          busy={fp.busy}
          onCancel={fp.cancel}
          onAccept={fp.accept}
        />
      )}

      {/* Browser upload/download jobs */}
      {(uploads.length > 0 || downloads.length > 0) && (
        <div className="glass flex shrink-0 flex-col gap-1.5 rounded-2xl p-3" data-testid="files-io-jobs">
          {uploads.map((u) => {
            const pct = u.total > 0 ? Math.min(100, Math.round((u.loaded / u.total) * 100)) : 0
            return (
              <div key={u.key} className="flex items-center gap-2 text-[11.5px]" data-testid="upload-job">
                <Upload size={12} className="shrink-0 text-cyan-300" />
                <span className="w-[30%] truncate text-slate-300" title={u.name}>{u.name}</span>
                <div className="h-1.5 min-w-0 flex-1 overflow-hidden rounded-full bg-white/10">
                  <div
                    className={`h-full rounded-full ${u.status === 'error' ? 'bg-rose-400' : u.status === 'done' ? 'bg-emerald-400' : 'bg-cyan-400'}`}
                    style={{ width: `${u.status === 'done' ? 100 : pct}%` }}
                  />
                </div>
                <span className="w-32 shrink-0 text-right font-mono text-[10.5px] text-slate-500">
                  {u.status === 'uploading'
                    ? `${formatBytes(u.loaded)} / ${formatBytes(u.total)}`
                    : u.status === 'done'
                      ? '完成'
                      : u.status === 'canceled'
                        ? u.error || '已取消'
                        : `失败：${u.error || ''}`}
                </span>
                {u.status === 'uploading' && (
                  <button type="button" className={iconBtn} title="取消上传" onClick={() => u.abort?.()}>
                    <X size={12} />
                  </button>
                )}
              </div>
            )
          })}
          {downloads.map((d) => {
            const pct = d.total > 0 ? Math.min(100, Math.round((d.loaded / d.total) * 100)) : 0
            return (
              <div key={d.key} className="flex items-center gap-2 text-[11.5px]" data-testid="download-job">
                <Download size={12} className="shrink-0 text-teal-300" />
                <span className="w-[30%] truncate text-slate-300" title={d.name}>{d.name}</span>
                <div className="h-1.5 min-w-0 flex-1 overflow-hidden rounded-full bg-white/10">
                  <div
                    className={`h-full rounded-full ${d.status === 'error' ? 'bg-rose-400' : d.status === 'done' ? 'bg-emerald-400' : 'bg-teal-400'}`}
                    style={{ width: `${d.status === 'done' ? 100 : pct}%` }}
                  />
                </div>
                <span className="w-32 shrink-0 text-right font-mono text-[10.5px] text-slate-500">
                  {d.status === 'downloading'
                    ? `${formatBytes(d.loaded)}${d.total ? ` / ${formatBytes(d.total)}` : ''}`
                    : d.status === 'done'
                      ? '完成'
                      : d.status === 'canceled'
                        ? '已取消'
                        : `失败：${d.error || ''}`}
                </span>
                {d.status === 'downloading' && (
                  <button type="button" className={iconBtn} title="取消下载" onClick={() => d.abort?.abort()}>
                    <X size={12} />
                  </button>
                )}
              </div>
            )
          })}
          <div className="flex justify-end">
            <button
              type="button"
              className="text-[10.5px] text-slate-500 hover:text-slate-300"
              onClick={() => {
                setUploads((p) => p.filter((u) => u.status === 'uploading'))
                setDownloads((p) => p.filter((d) => d.status === 'downloading'))
              }}
            >
              清除已完成
            </button>
          </div>
        </div>
      )}

      <TransfersBar transfers={transfers} onCancel={onTransferCancel} onClear={onTransferClear} />

      {/* Two panes (stack vertically on phones) */}
      <div className="flex min-h-0 flex-1 flex-col gap-2 overflow-y-auto md:flex-row md:overflow-visible">
        {renderPane('left', leftLoc, leftPane, leftSel, setLeftSel, rightLoc, rightPane)}
        <div className="hidden shrink-0 items-center justify-center text-slate-600 md:flex">
          <Server size={14} />
        </div>
        {renderPane('right', rightLoc, rightPane, rightSel, setRightSel, leftLoc, leftPane)}
      </div>
    </div>
  )
}
