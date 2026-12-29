import { useEffect, useMemo, useState } from 'react'
import { Eye, EyeOff, Server, Terminal } from 'lucide-react'
import type { Device } from '../../api/types'
import type { SshConnection, SshConnectionInput } from '../../api/ssh'
import { deviceTitle, isTailnet } from '../../lib/deviceMeta'

export interface ConnectionPrefill {
  deviceId?: number
  host?: string
  port?: number
  username?: string
  name?: string
}

interface ConnectionDialogProps {
  open: boolean
  /** Existing connection when editing; null = create. */
  editing: SshConnection | null
  devices: Device[]
  prefill?: ConnectionPrefill | null
  onCancel: () => void
  /** Throws on failure; the dialog shows the error inline and stays open. */
  onSubmit: (input: SshConnectionInput, editing: SshConnection | null) => Promise<void>
}

function resolveDeviceHost(d: Device | undefined): string {
  if (!d) return ''
  if (d.ip) return d.ip
  if (isTailnet(d) && d.tailnet_dns_name) return d.tailnet_dns_name
  return ''
}

const inputCls =
  'w-full rounded-xl border border-white/10 bg-white/[0.04] px-3 py-2 text-[13px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-cyan-300/50 focus:bg-white/[0.06]'

/**
 * Create / edit SSH connection dialog. Selecting a device leaves host empty
 * ("follow device"): the placeholder shows the resolved address; typing a host
 * overrides it. Editing never echoes saved secrets — blank means unchanged,
 * and the "clear saved credentials" checkbox removes them.
 */
export function ConnectionDialog({ open, editing, devices, prefill, onCancel, onSubmit }: ConnectionDialogProps) {
  const [deviceId, setDeviceId] = useState<string>('')
  const [name, setName] = useState('')
  const [host, setHost] = useState('')
  const [port, setPort] = useState('22')
  const [username, setUsername] = useState('')
  const [authType, setAuthType] = useState<'password' | 'key'>('password')
  const [password, setPassword] = useState('')
  const [privateKey, setPrivateKey] = useState('')
  const [passphrase, setPassphrase] = useState('')
  const [clearSecret, setClearSecret] = useState(false)
  const [defaultDir, setDefaultDir] = useState('')
  const [note, setNote] = useState('')
  const [showSecret, setShowSecret] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)

  // Hydrate form whenever the dialog opens / target changes.
  useEffect(() => {
    if (!open) return
    setError(null)
    setSaving(false)
    setShowSecret(false)
    if (editing) {
      setDeviceId(editing.device_id != null ? String(editing.device_id) : '')
      setName(editing.name ?? '')
      setHost(editing.host ?? '')
      setPort(String(editing.port || 22))
      setUsername(editing.username ?? '')
      setAuthType(editing.auth_type === 'key' ? 'key' : 'password')
      setPassword('')
      setPrivateKey('')
      setPassphrase('')
      setClearSecret(false)
      setDefaultDir(editing.default_dir ?? '')
      setNote(editing.note ?? '')
    } else {
      const p = prefill ?? {}
      setDeviceId(p.deviceId != null ? String(p.deviceId) : '')
      setName(p.name ?? '')
      setHost(p.host ?? '')
      setPort(String(p.port || 22))
      setUsername(p.username ?? '')
      setAuthType('password')
      setPassword('')
      setPrivateKey('')
      setPassphrase('')
      setClearSecret(false)
      setDefaultDir('')
      setNote('')
    }
  }, [open, editing, prefill])

  useEffect(() => {
    if (!open) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !saving) onCancel()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [open, saving, onCancel])

  const sortedDevices = useMemo(
    () =>
      [...devices].sort(
        (a, b) =>
          Number(b.online) - Number(a.online) ||
          deviceTitle(a).localeCompare(deviceTitle(b), 'zh-CN'),
      ),
    [devices],
  )
  const selectedDevice = deviceId ? devices.find((d) => String(d.id) === deviceId) : undefined
  const resolvedHost = resolveDeviceHost(selectedDevice)
  const editingHasSaved = Boolean(editing?.has_secret)

  if (!open) return null

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (saving) return
    setError(null)
    const portNum = Number(port)
    if (!Number.isInteger(portNum) || portNum < 1 || portNum > 65535) {
      setError('端口需为 1-65535 的整数')
      return
    }
    if (!deviceId && !host.trim()) {
      setError('请选择关联设备或填写主机地址')
      return
    }
    const input: SshConnectionInput = {
      name: name.trim(),
      host: host.trim(),
      port: portNum,
      username: username.trim(),
      device_id: deviceId ? Number(deviceId) : null,
      auth_type: authType,
      default_dir: defaultDir.trim(),
      note: note.trim(),
    }
    if (clearSecret) {
      input.clear_secret = true
    } else if (authType === 'password') {
      if (password) input.password = password
    } else {
      if (privateKey.trim()) {
        input.private_key = privateKey
        if (passphrase) input.passphrase = passphrase
      }
    }
    if (!editing) {
      // Create: empty fields are omitted so the backend applies defaults.
      if (!input.name) delete input.name
      if (!input.default_dir) delete input.default_dir
      if (!input.note) delete input.note
      if (!input.username) delete input.username
    }
    setSaving(true)
    try {
      await onSubmit(input, editing)
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存失败')
    } finally {
      setSaving(false)
    }
  }

  return (
    <div
      className="fixed inset-0 z-[960] flex items-center justify-center bg-black/60 p-2 backdrop-blur-sm"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget && !saving) onCancel()
      }}
      role="dialog"
      aria-modal="true"
      aria-label={editing ? '编辑 SSH 连接' : '新建 SSH 连接'}
      data-testid="connection-dialog"
    >
      <form
        onSubmit={(e) => void submit(e)}
        className="glass-strong flex max-h-[calc(100dvh-1rem)] w-full max-w-[min(520px,calc(100vw-1rem))] flex-col overflow-hidden rounded-2xl"
      >
        <div className="flex items-center gap-2.5 border-b border-white/8 px-5 py-3.5">
          <span className="flex h-8 w-8 items-center justify-center rounded-xl border border-cyan-300/30 bg-cyan-400/12 text-cyan-200">
            {editing ? <Server size={15} /> : <Terminal size={15} />}
          </span>
          <div className="min-w-0">
            <div className="text-[14px] font-semibold text-slate-100">{editing ? '编辑 SSH 连接' : '新建 SSH 连接'}</div>
            {editing && (
              <div className="truncate text-[11px] text-slate-500">
                {editing.effective_host || editing.host || editing.resolved_host || '—'}:{editing.port}
                {editing.has_secret ? ` · 已保存${editing.secret_hint ? `（${editing.secret_hint}）` : '凭据'}` : ' · 未保存凭据'}
              </div>
            )}
          </div>
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4">
          <label className="mb-3 block">
            <span className="mb-1.5 block text-[11.5px] text-slate-400">关联设备（可选）</span>
            <select
              value={deviceId}
              onChange={(e) => setDeviceId(e.target.value)}
              data-testid="conn-device-select"
              className="w-full rounded-xl border border-white/10 bg-ink-800 px-3 py-2 text-[13px] text-slate-200 outline-none focus:border-cyan-300/50"
            >
              <option value="">不关联设备（手填主机地址）</option>
              {sortedDevices.map((d) => (
                <option key={d.id} value={String(d.id)}>
                  {deviceTitle(d)} · {d.ip || (isTailnet(d) ? d.tailnet_dns_name || 'Tailscale' : '无 IP')}
                  {d.online ? '' : '（离线）'}
                </option>
              ))}
            </select>
            <span className="mt-1 block text-[10.5px] text-slate-500">
              关联设备后主机地址留空即自动跟随设备当前 IP（设备 IP 变化时无需改配置）；手填地址则覆盖。
            </span>
          </label>

          <div className="mb-3 grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="block">
              <span className="mb-1.5 block text-[11.5px] text-slate-400">名称</span>
              <input
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={selectedDevice ? deviceTitle(selectedDevice) : host.trim() || '显示名称'}
                data-testid="conn-name"
                className={inputCls}
              />
            </label>
            <label className="block">
              <span className="mb-1.5 block text-[11.5px] text-slate-400">用户名</span>
              <input
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="root"
                autoComplete="off"
                data-testid="conn-username"
                className={inputCls}
              />
            </label>
          </div>

          <div className="mb-3 grid grid-cols-[1fr_96px] gap-3">
            <label className="block">
              <span className="mb-1.5 block text-[11.5px] text-slate-400">
                主机地址
                {selectedDevice && (
                  <span className="ml-1 text-[10.5px] text-cyan-300/80">留空 = 跟随设备</span>
                )}
              </span>
              <input
                value={host}
                onChange={(e) => setHost(e.target.value)}
                placeholder={
                  selectedDevice
                    ? resolvedHost || '关联设备暂无可用 IP'
                    : '192.168.1.59 或主机名'
                }
                spellCheck={false}
                autoComplete="off"
                data-testid="conn-host"
                className={inputCls + ' font-mono'}
              />
            </label>
            <label className="block">
              <span className="mb-1.5 block text-[11.5px] text-slate-400">端口</span>
              <input
                value={port}
                onChange={(e) => setPort(e.target.value.replace(/[^\d]/g, ''))}
                inputMode="numeric"
                placeholder="22"
                data-testid="conn-port"
                className={inputCls + ' font-mono'}
              />
            </label>
          </div>

          <div className="mb-3">
            <span className="mb-1.5 block text-[11.5px] text-slate-400">认证方式</span>
            <div className="flex rounded-xl border border-white/10 bg-white/[0.03] p-0.5" role="group" aria-label="认证方式">
              {(
                [
                  ['password', '密码'],
                  ['key', '私钥'],
                ] as const
              ).map(([k, label]) => (
                <button
                  key={k}
                  type="button"
                  onClick={() => setAuthType(k)}
                  aria-pressed={authType === k}
                  data-testid={`conn-auth-${k}`}
                  className={[
                    'flex-1 rounded-lg px-2.5 py-1.5 text-[12px] transition-colors',
                    authType === k ? 'bg-cyan-400/18 text-cyan-100' : 'text-slate-400 hover:text-slate-200',
                  ].join(' ')}
                >
                  {label}
                </button>
              ))}
            </div>
          </div>

          {!clearSecret && (
            <div className="mb-3 rounded-xl border border-white/8 bg-white/[0.02] p-3">
              {authType === 'password' ? (
                <label className="block">
                  <span className="mb-1.5 block text-[11.5px] text-slate-400">
                    {editingHasSaved ? '密码（编辑时不回显，留空 = 不改）' : '密码'}
                  </span>
                  <div className="relative">
                    <input
                      type={showSecret ? 'text' : 'password'}
                      value={password}
                      autoComplete="new-password"
                      onChange={(e) => setPassword(e.target.value)}
                      placeholder={editingHasSaved ? '已保存密码（留空保持不变）' : '输入 SSH 登录密码（保存后加密存储）'}
                      data-testid="conn-password"
                      className={inputCls + ' pr-10'}
                    />
                    <button
                      type="button"
                      onClick={() => setShowSecret((v) => !v)}
                      aria-label={showSecret ? '隐藏' : '显示'}
                      tabIndex={-1}
                      className="absolute top-1/2 right-2.5 -translate-y-1/2 rounded p-1 text-slate-500 hover:text-slate-200"
                    >
                      {showSecret ? <EyeOff size={14} /> : <Eye size={14} />}
                    </button>
                  </div>
                </label>
              ) : (
                <>
                  <label className="mb-3 block">
                    <span className="mb-1.5 block text-[11.5px] text-slate-400">
                      {editingHasSaved ? '私钥（编辑时不回显，留空 = 不改）' : '私钥（OpenSSH / PEM 文本）'}
                    </span>
                    <textarea
                      value={privateKey}
                      rows={4}
                      spellCheck={false}
                      onChange={(e) => setPrivateKey(e.target.value)}
                      placeholder={
                        editingHasSaved
                          ? '已保存私钥（留空保持不变）'
                          : '-----BEGIN OPENSSH PRIVATE KEY-----\n…'
                      }
                      data-testid="conn-private-key"
                      className={inputCls + ' resize-y font-mono text-[11.5px]'}
                    />
                  </label>
                  <label className="block">
                    <span className="mb-1.5 block text-[11.5px] text-slate-400">私钥口令（可选）</span>
                    <input
                      type={showSecret ? 'text' : 'password'}
                      value={passphrase}
                      autoComplete="new-password"
                      onChange={(e) => setPassphrase(e.target.value)}
                      placeholder="未加密的私钥留空"
                      data-testid="conn-passphrase"
                      className={inputCls}
                    />
                  </label>
                </>
              )}
              {editingHasSaved && (
                <label className="mt-3 flex cursor-pointer items-center gap-2 text-[11.5px] text-slate-300">
                  <input
                    type="checkbox"
                    checked={clearSecret}
                    onChange={(e) => setClearSecret(e.target.checked)}
                    data-testid="conn-clear-secret"
                    className="h-3.5 w-3.5 accent-rose-400"
                  />
                  清除已保存凭据（保存后该连接变为未保存凭据）
                </label>
              )}
            </div>
          )}

          {clearSecret && editingHasSaved && (
            <div className="mb-3 rounded-xl border border-rose-300/25 bg-rose-500/10 px-3 py-2 text-[11.5px] text-rose-200">
              保存后将清除该连接已保存的凭据；终端/文件操作需要每次临时输入密码或私钥。
            </div>
          )}

          <div className="mb-3 grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="block">
              <span className="mb-1.5 block text-[11.5px] text-slate-400">默认目录（文件管理器起始）</span>
              <input
                value={defaultDir}
                onChange={(e) => setDefaultDir(e.target.value)}
                placeholder="留空 = 登录目录"
                spellCheck={false}
                data-testid="conn-default-dir"
                className={inputCls + ' font-mono'}
              />
            </label>
            <label className="block">
              <span className="mb-1.5 block text-[11.5px] text-slate-400">备注</span>
              <input
                value={note}
                onChange={(e) => setNote(e.target.value)}
                placeholder="可选"
                data-testid="conn-note"
                className={inputCls}
              />
            </label>
          </div>

          {error && (
            <div
              className="rounded-xl border border-rose-300/30 bg-rose-500/12 px-3 py-2 text-[11.5px] leading-relaxed text-rose-200"
              role="alert"
              data-testid="conn-error"
            >
              {error}
            </div>
          )}
        </div>

        <div className="flex items-center justify-end gap-2 border-t border-white/8 px-5 py-3">
          <button
            type="button"
            onClick={onCancel}
            disabled={saving}
            className="rounded-xl px-3.5 py-2 text-[12.5px] text-slate-400 transition-colors hover:bg-white/[0.06] hover:text-slate-200 disabled:opacity-50"
          >
            取消
          </button>
          <button
            type="submit"
            disabled={saving}
            data-testid="conn-submit"
            className="rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 shadow-[0_0_20px_-4px_rgba(34,211,238,0.7)] transition-opacity hover:opacity-90 disabled:opacity-50"
          >
            {saving ? '保存中…' : editing ? '保存修改' : '创建连接'}
          </button>
        </div>
      </form>
    </div>
  )
}
