import { ApiError, errorMessage } from './client'

// ---------------------------------------------------------------------------
// Types — mirror the backend contract (docs/superpowers/specs/2026-12-29-ssh-client-design.md)
// ---------------------------------------------------------------------------

export interface AuthStatus {
  authenticated: boolean
  setup_required: boolean
  unlocked: boolean
}

export interface SshDeviceRef {
  id: number
  name: string
  ip: string
  online: boolean
}

export type SshAuthType = 'password' | 'key'

export interface SshConnection {
  id: number
  name: string
  host: string
  resolved_host?: string
  effective_host?: string
  port: number
  username: string
  device_id?: number | null
  device?: SshDeviceRef | null
  auth_type: SshAuthType
  has_secret: boolean
  secret_hint?: string
  host_key_fingerprint?: string
  host_key_algo?: string
  terminal_type?: string
  default_dir?: string
  note?: string
  created_at?: number
  updated_at?: number
}

export interface SshConnectionInput {
  name?: string
  host?: string
  port?: number
  username?: string
  device_id?: number | null
  auth_type?: SshAuthType
  password?: string
  private_key?: string
  passphrase?: string
  default_dir?: string
  note?: string
  clear_secret?: boolean
}

export interface SshTestResult {
  ok: boolean
  server_version?: string
  latency_ms?: number
  host_key_fingerprint?: string
  host_key_algo?: string
  host_key_new?: boolean
  error?: string
  code?: string
}

export type HostKeyCode = 'host_key_untrusted' | 'host_key_mismatch'

export interface HostKeyConflict {
  code: HostKeyCode
  error: string
  host_key_fingerprint: string
  host_key_algo: string
}

export interface TerminalPrepareResponse {
  connect_token: string
  expires_in: number
  host: string
  port: number
  username: string
}

export interface FsEntry {
  name: string
  is_dir: boolean
  size: number
  mode?: string | number
  mtime: number
  is_symlink?: boolean
}

export interface FsListResponse {
  path: string
  parent?: string
  entries: FsEntry[]
  truncated?: boolean
}

export interface FsStatResponse {
  exists: boolean
  is_dir: boolean
  size: number
  mode?: string | number
  mtime?: number
}

export type SshTransferDirection = 'upload' | 'download' | 'copy' | 'move'
export type SshTransferStatus = 'running' | 'done' | 'failed' | 'canceled'

export interface SshTransfer {
  id: number
  connection_id?: number | null
  direction: SshTransferDirection
  src_kind: 'host' | 'sftp'
  src_connection_id?: number | null
  src_path: string
  dst_kind: 'host' | 'sftp'
  dst_connection_id?: number | null
  dst_path: string
  kind: 'file' | 'dir'
  total_bytes: number
  transferred_bytes: number
  status: SshTransferStatus
  error?: string
  created_at?: number
  finished_at?: number
  src_connection_name?: string
  dst_connection_name?: string
}

export interface SshTransferEvent {
  transfer_id: number
  status: SshTransferStatus
  total_bytes?: number
  transferred_bytes?: number
  error?: string
  finished_at?: number
}

export interface TransferCreateInput {
  src_connection_id: number
  src_path: string
  dst_connection_id: number
  dst_path: string
  mode: 'copy' | 'move'
  overwrite?: boolean
  trust_src_host_key?: boolean
  trust_dst_host_key?: boolean
}

export interface TransferCreateResponse {
  transfer_id: number
  status: SshTransferStatus
  kind: 'file' | 'dir'
}

/** One-shot credential used for HTTP requests on connections without saved secrets. */
export interface TempCreds {
  password?: string
  private_key?: string
  passphrase?: string
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

/** True when the connection has a saved secret, or the caller supplies one now. */
export function hasUsableCred(conn: Pick<SshConnection, 'has_secret'>, temp?: TempCreds | null): boolean {
  if (conn.has_secret) return true
  if (!temp) return false
  return Boolean(temp.password || temp.private_key)
}

/** base64-encode a UTF-8 string (for X-Ssh-Temp-Cred). */
export function base64Utf8(text: string): string {
  const bytes = new TextEncoder().encode(text)
  let bin = ''
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i])
  return btoa(bin)
}

export function encodeTempCred(temp: TempCreds): string {
  return base64Utf8(JSON.stringify(temp))
}

/** Extract `{code, host_key_fingerprint, host_key_algo}` from a 409 fingerprint error. */
export function asHostKeyConflict(err: unknown): HostKeyConflict | null {
  if (!(err instanceof ApiError) || err.status !== 409) return null
  const body = err.body
  if (!body || typeof body !== 'object') return null
  const b = body as Record<string, unknown>
  const code = b.code
  if (code !== 'host_key_untrusted' && code !== 'host_key_mismatch') return null
  return {
    code,
    error: typeof b.error === 'string' ? b.error : err.message,
    host_key_fingerprint: typeof b.host_key_fingerprint === 'string' ? b.host_key_fingerprint : '',
    host_key_algo: typeof b.host_key_algo === 'string' ? b.host_key_algo : '',
  }
}

/** Error code from an ApiError body (e.g. "locked", "exists", "host_key_untrusted"). */
export function apiErrorCode(err: unknown): string {
  if (err instanceof ApiError && err.body && typeof err.body === 'object') {
    const c = (err.body as Record<string, unknown>).code
    if (typeof c === 'string') return c
  }
  return ''
}

/** True when the backend answered with the SPA fallback / 404 (old backend without SSH). */
export function isNotImplemented(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 404 || err.status === 501 || err.status === 405)
}

/** True when a failed request was aborted by the user (upload/download cancel). */
export function isAbortError(err: unknown): boolean {
  if (!(err instanceof ApiError)) return false
  if (err.name === 'AbortError') return true
  if (err.status === 0 && (err.message === '已取消' || err.body === 'aborted')) return true
  return false
}

async function parseErrorResponse(res: Response): Promise<ApiError> {
  const raw = await res.text().catch(() => '')
  let body: unknown = undefined
  if (raw) {
    try {
      body = JSON.parse(raw)
    } catch {
      body = undefined
    }
  }
  const detail = errorMessage(body, raw && raw.length < 240 ? raw : `${res.status} ${res.statusText}`)
  return new ApiError(res.status, detail || `${res.status} ${res.statusText}`, body)
}

function assertObject<T>(data: T, path: string): T {
  if (data == null || typeof data !== 'object') {
    throw new ApiError(404, `后端尚未提供 ${path} 接口`, undefined)
  }
  return data
}

async function rawRequest<T>(path: string, init?: RequestInit): Promise<T> {
  const method = (init?.method ?? 'GET').toUpperCase()
  const headers: Record<string, string> = {
    Accept: 'application/json',
    ...(method !== 'GET' && method !== 'HEAD' ? { 'X-Lantern-Csrf': '1' } : {}),
    ...(init?.body ? { 'Content-Type': 'application/json' } : {}),
    ...((init?.headers as Record<string, string> | undefined) ?? {}),
  }
  let res: Response
  try {
    res = await fetch(path, { credentials: 'same-origin', ...init, headers })
  } catch {
    throw new ApiError(0, '无法连接后端服务', undefined)
  }
  if (!res.ok) throw await parseErrorResponse(res)
  if (res.status === 204) return undefined as T
  const ct = res.headers.get('content-type') ?? ''
  if (!ct.includes('json')) return (await res.text()) as unknown as T
  return (await res.json()) as T
}

// ---------------------------------------------------------------------------
// Auth
// ---------------------------------------------------------------------------

export async function fetchAuthStatus(): Promise<AuthStatus> {
  const data = await rawRequest<AuthStatus>('/api/auth/status')
  const d = assertObject(data, '/api/auth/status')
  return {
    authenticated: Boolean(d.authenticated),
    setup_required: Boolean(d.setup_required),
    unlocked: d.unlocked !== false,
  }
}

export async function authSetup(password: string): Promise<AuthStatus> {
  const data = await rawRequest<Partial<AuthStatus> | null>('/api/auth/setup', {
    method: 'POST',
    body: JSON.stringify({ password }),
  })
  return {
    authenticated: true,
    setup_required: false,
    unlocked: data?.unlocked !== false,
  }
}

/** Login / unlock. Returns the fresh status (unlocked reflects KEK state). */
export async function authLogin(password: string): Promise<AuthStatus> {
  const data = await rawRequest<Partial<AuthStatus> | null>('/api/auth/login', {
    method: 'POST',
    body: JSON.stringify({ password }),
  })
  return {
    authenticated: true,
    setup_required: false,
    unlocked: data?.unlocked !== false,
  }
}

export async function authLogout(): Promise<void> {
  await rawRequest('/api/auth/logout', { method: 'POST' })
}

export async function changePassword(current: string, next: string): Promise<{ ok: boolean; reencrypted: number }> {
  const data = await rawRequest<{ ok?: boolean; reencrypted?: number } | null>('/api/auth/password', {
    method: 'POST',
    body: JSON.stringify({ current, new: next }),
  })
  return { ok: data?.ok !== false, reencrypted: data?.reencrypted ?? 0 }
}

// ---------------------------------------------------------------------------
// SSH connections
// ---------------------------------------------------------------------------

export async function listSshConnections(): Promise<SshConnection[]> {
  const data = await rawRequest<{ connections?: SshConnection[] } | SshConnection[]>('/api/ssh/connections')
  assertObject(data, '/api/ssh/connections')
  if (Array.isArray(data)) return data
  return Array.isArray(data.connections) ? data.connections : []
}

export async function createSshConnection(input: SshConnectionInput): Promise<SshConnection> {
  const data = assertObject(
    await rawRequest<SshConnection>('/api/ssh/connections', { method: 'POST', body: JSON.stringify(input) }),
    '/api/ssh/connections',
  )
  return data
}

export async function updateSshConnection(id: number, input: SshConnectionInput): Promise<SshConnection> {
  const data = assertObject(
    await rawRequest<SshConnection>(`/api/ssh/connections/${id}`, { method: 'PUT', body: JSON.stringify(input) }),
    `/api/ssh/connections/${id}`,
  )
  return data
}

export async function deleteSshConnection(id: number): Promise<void> {
  await rawRequest(`/api/ssh/connections/${id}`, { method: 'DELETE' })
}

export interface TestConnectionOptions {
  trust_host_key?: boolean
  password?: string
  private_key?: string
  passphrase?: string
}

export async function testSshConnection(id: number, opts: TestConnectionOptions = {}): Promise<SshTestResult> {
  const body: Record<string, unknown> = {}
  if (opts.trust_host_key) body.trust_host_key = true
  if (opts.password) body.password = opts.password
  if (opts.private_key) body.private_key = opts.private_key
  if (opts.passphrase) body.passphrase = opts.passphrase
  const data = await rawRequest<SshTestResult>(`/api/ssh/connections/${id}/test`, {
    method: 'POST',
    body: JSON.stringify(body),
  })
  return { ok: Boolean(data?.ok), ...(data ?? {}) }
}

export async function acceptSshHostKey(id: number, fingerprint: string): Promise<void> {
  await rawRequest(`/api/ssh/connections/${id}/host-key`, {
    method: 'POST',
    body: JSON.stringify({ accept: true, fingerprint }),
  })
}

// ---------------------------------------------------------------------------
// Terminal
// ---------------------------------------------------------------------------

export interface PrepareTerminalOptions {
  cols?: number
  rows?: number
  trust_host_key?: boolean
  password?: string
  private_key?: string
  passphrase?: string
}

export async function prepareTerminal(id: number, opts: PrepareTerminalOptions = {}): Promise<TerminalPrepareResponse> {
  const body: Record<string, unknown> = {}
  if (opts.cols) body.cols = opts.cols
  if (opts.rows) body.rows = opts.rows
  if (opts.trust_host_key) body.trust_host_key = true
  if (opts.password) body.password = opts.password
  if (opts.private_key) body.private_key = opts.private_key
  if (opts.passphrase) body.passphrase = opts.passphrase
  const data = await rawRequest<TerminalPrepareResponse>(`/api/ssh/connections/${id}/terminal/prepare`, {
    method: 'POST',
    body: JSON.stringify(body),
  })
  if (!data || typeof data.connect_token !== 'string') {
    throw new ApiError(500, '终端预检响应无效', data)
  }
  return data
}

/** Build the WebSocket URL for the terminal stream (ws/wss matches page scheme). */
export function terminalWsUrl(connId: number, token: string, cols: number, rows: number): string {
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  const q = new URLSearchParams({ token, cols: String(cols), rows: String(rows) })
  return `${proto}//${window.location.host}/api/ssh/connections/${connId}/terminal?${q.toString()}`
}

// ---------------------------------------------------------------------------
// File system (SFTP via server)
// ---------------------------------------------------------------------------

export interface CredRequestOptions {
  trustHostKey?: boolean
  temp?: TempCreds | null
  signal?: AbortSignal
}

function buildCredQuery(opts: CredRequestOptions, extra?: Record<string, string>): string {
  const q = new URLSearchParams()
  if (extra) for (const [k, v] of Object.entries(extra)) q.set(k, v)
  if (opts.trustHostKey) q.set('trust_host_key', '1')
  const qs = q.toString()
  return qs ? `?${qs}` : ''
}

function credHeaders(opts: CredRequestOptions): Record<string, string> {
  const h: Record<string, string> = {}
  if (opts.temp && (opts.temp.password || opts.temp.private_key)) {
    h['X-Ssh-Temp-Cred'] = encodeTempCred(opts.temp)
  }
  return h
}

async function fsRequest<T>(path: string, opts: CredRequestOptions, init?: RequestInit): Promise<T> {
  const method = (init?.method ?? 'GET').toUpperCase()
  const headers: Record<string, string> = {
    Accept: 'application/json',
    ...(method !== 'GET' && method !== 'HEAD' ? { 'X-Lantern-Csrf': '1' } : {}),
    ...(init?.body ? { 'Content-Type': 'application/json' } : {}),
    ...credHeaders(opts),
  }
  let res: Response
  try {
    res = await fetch(path, { credentials: 'same-origin', ...init, headers, signal: opts.signal })
  } catch (err) {
    if ((err as Error)?.name === 'AbortError') {
      const e = new ApiError(0, '已取消', 'aborted')
      e.name = 'AbortError'
      throw e
    }
    throw new ApiError(0, '无法连接后端服务', undefined)
  }
  if (!res.ok) throw await parseErrorResponse(res)
  if (res.status === 204) return undefined as T
  const ct = res.headers.get('content-type') ?? ''
  if (!ct.includes('json')) return (await res.text()) as unknown as T
  return (await res.json()) as T
}

export async function listFs(connId: number, path: string, opts: CredRequestOptions = {}): Promise<FsListResponse> {
  const data = await fsRequest<FsListResponse>(
    `/api/ssh/connections/${connId}/fs${buildCredQuery(opts, path ? { path } : undefined)}`,
    opts,
  )
  assertObject(data, 'fs')
  return {
    path: typeof data.path === 'string' ? data.path : path,
    parent: typeof data.parent === 'string' ? data.parent : undefined,
    entries: Array.isArray(data.entries) ? data.entries : [],
    truncated: Boolean(data.truncated),
  }
}

export async function statFs(connId: number, path: string, opts: CredRequestOptions = {}): Promise<FsStatResponse> {
  const data = await fsRequest<FsStatResponse>(
    `/api/ssh/connections/${connId}/fs/stat${buildCredQuery(opts, { path })}`,
    opts,
  )
  return data
}

export async function mkdirFs(connId: number, path: string, dir: string, opts: CredRequestOptions = {}): Promise<{ path?: string }> {
  const data = await fsRequest<{ path?: string }>(`/api/ssh/connections/${connId}/fs/mkdir${buildCredQuery(opts)}`, opts, {
    method: 'POST',
    body: JSON.stringify({ path, dir }),
  })
  return data ?? {}
}

export async function renameFs(connId: number, from: string, to: string, opts: CredRequestOptions = {}): Promise<void> {
  await fsRequest(`/api/ssh/connections/${connId}/fs/rename${buildCredQuery(opts)}`, opts, {
    method: 'POST',
    body: JSON.stringify({ from, to }),
  })
}

export async function deleteFs(
  connId: number,
  paths: string[],
  recursive = false,
  opts: CredRequestOptions = {},
): Promise<void> {
  const body: Record<string, unknown> = { paths }
  if (recursive) body.recursive = true
  await fsRequest(`/api/ssh/connections/${connId}/fs/delete${buildCredQuery(opts)}`, opts, {
    method: 'POST',
    body: JSON.stringify(body),
  })
}

export interface UploadOptions extends CredRequestOptions {
  overwrite?: boolean
  onProgress?: (loaded: number, total: number) => void
}

export interface UploadResult {
  path: string
  size: number
}

/**
 * Upload a browser File to a remote directory via XHR (upload progress + abort).
 * 409 with `code:"exists"` is thrown as ApiError(409) so callers can offer overwrite.
 */
export function uploadFile(
  connId: number,
  dir: string,
  file: File,
  opts: UploadOptions = {},
): { promise: Promise<UploadResult>; abort: () => void } {
  const q = new URLSearchParams()
  if (dir) q.set('path', dir)
  q.set('name', file.name)
  if (opts.overwrite) q.set('overwrite', '1')
  if (opts.trustHostKey) q.set('trust_host_key', '1')
  const url = `/api/ssh/connections/${connId}/fs/upload?${q.toString()}`

  const xhr = new XMLHttpRequest()
  let aborted = false
  let onAbort: (() => void) | null = null

  const promise = new Promise<UploadResult>((resolve, reject) => {
    const abortReject = () => {
      const e = new ApiError(0, '已取消', 'aborted')
      e.name = 'AbortError'
      reject(e)
    }
    onAbort = abortReject
    xhr.open('POST', url, true)
    xhr.withCredentials = true
    xhr.setRequestHeader('X-Lantern-Csrf', '1')
    xhr.setRequestHeader('Content-Type', file.type || 'application/octet-stream')
    const th = credHeaders(opts)
    for (const [k, v] of Object.entries(th)) xhr.setRequestHeader(k, v)
    xhr.upload.onprogress = (ev) => {
      if (ev.lengthComputable) opts.onProgress?.(ev.loaded, ev.total)
      else opts.onProgress?.(ev.loaded, file.size)
    }
    xhr.onload = () => {
      if (aborted) return
      let body: unknown = undefined
      try {
        body = xhr.responseText ? JSON.parse(xhr.responseText) : undefined
      } catch {
        body = undefined
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        const b = (body ?? {}) as Partial<UploadResult>
        resolve({ path: typeof b.path === 'string' ? b.path : `${dir}/${file.name}`, size: b.size ?? file.size })
        return
      }
      const detail = errorMessage(body, xhr.responseText && xhr.responseText.length < 240 ? xhr.responseText : `${xhr.status} ${xhr.statusText}`)
      reject(new ApiError(xhr.status, detail || `${xhr.status} ${xhr.statusText}`, body))
    }
    xhr.onerror = () => reject(new ApiError(0, '上传失败：网络错误', undefined))
    xhr.onabort = () => {
      aborted = true
      abortReject()
    }
    if (opts.signal) {
      if (opts.signal.aborted) {
        xhr.abort()
        return
      }
      opts.signal.addEventListener('abort', () => xhr.abort(), { once: true })
    }
    xhr.send(file)
  })
  // Avoid unhandled rejection when abort() is called before the caller awaits.
  void promise.catch(() => {})
  return {
    promise,
    abort: () => {
      void onAbort
      xhr.abort()
    },
  }
}

export interface DownloadResult {
  blob: Blob
  filename: string
  size: number
}

/**
 * Download a remote file via fetch streaming (progress via Content-Length).
 * Returns a Blob; callers save it with saveBlobToDisk.
 */
export async function downloadFile(connId: number, path: string, opts: CredRequestOptions & { onProgress?: (loaded: number, total: number) => void } = {}): Promise<DownloadResult> {
  const url = `/api/ssh/connections/${connId}/fs/download${buildCredQuery(opts, { path })}`
  let res: Response
  try {
    res = await fetch(url, { credentials: 'same-origin', headers: credHeaders(opts), signal: opts.signal })
  } catch (err) {
    if ((err as Error)?.name === 'AbortError') {
      const e = new ApiError(0, '已取消', 'aborted')
      e.name = 'AbortError'
      throw e
    }
    throw new ApiError(0, '无法连接后端服务', undefined)
  }
  if (!res.ok) throw await parseErrorResponse(res)
  const total = Number(res.headers.get('content-length') ?? '') || 0
  const filename = parseFilenameFromDisposition(res.headers.get('content-disposition')) || path.split('/').filter(Boolean).pop() || 'download'
  if (!res.body) {
    const blob = await res.blob()
    opts.onProgress?.(blob.size, total || blob.size)
    return { blob, filename, size: blob.size }
  }
  const reader = res.body.getReader()
  const chunks: Uint8Array[] = []
  let loaded = 0
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      if (value) {
        chunks.push(value)
        loaded += value.length
        opts.onProgress?.(loaded, total)
      }
    }
  } catch (err) {
    if ((err as Error)?.name === 'AbortError') {
      const e = new ApiError(0, '已取消', 'aborted')
      e.name = 'AbortError'
      throw e
    }
    throw new ApiError(0, '下载中断', undefined)
  }
  const blob = new Blob(chunks as BlobPart[])
  return { blob, filename, size: loaded }
}

function parseFilenameFromDisposition(header: string | null): string {
  if (!header) return ''
  const star = /filename\*\s*=\s*[^']*''([^;]+)/i.exec(header)
  if (star?.[1]) {
    try {
      return decodeURIComponent(star[1].trim().replace(/^"|"$/g, ''))
    } catch {
      return star[1].trim()
    }
  }
  const plain = /filename\s*=\s*"?([^";]+)"?/i.exec(header)
  return plain?.[1]?.trim() ?? ''
}

/** Trigger a browser download for a Blob. */
export function saveBlobToDisk(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

// ---------------------------------------------------------------------------
// Device ↔ device transfers
// ---------------------------------------------------------------------------

export async function listTransfers(limit = 20): Promise<SshTransfer[]> {
  const data = await rawRequest<{ transfers?: SshTransfer[] } | SshTransfer[]>(`/api/ssh/transfers?limit=${limit}`)
  assertObject(data, '/api/ssh/transfers')
  if (Array.isArray(data)) return data
  return Array.isArray(data.transfers) ? data.transfers : []
}

export async function createTransfer(input: TransferCreateInput): Promise<TransferCreateResponse> {
  const data = await rawRequest<TransferCreateResponse>('/api/ssh/transfers', {
    method: 'POST',
    body: JSON.stringify(input),
  })
  if (!data || typeof data.transfer_id !== 'number') {
    throw new ApiError(500, '传输响应无效', data)
  }
  return data
}

export async function cancelTransfer(id: number): Promise<void> {
  await rawRequest(`/api/ssh/transfers/${id}/cancel`, { method: 'POST' })
}

export async function deleteTransfer(id: number): Promise<void> {
  await rawRequest(`/api/ssh/transfers/${id}`, { method: 'DELETE' })
}

export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n < 0) return '—'
  if (n < 1024) return `${n} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let v = n / 1024
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)} ${units[i]}`
}
