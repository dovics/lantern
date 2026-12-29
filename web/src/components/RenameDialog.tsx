import { useEffect, useState } from 'react'
import { Tag } from 'lucide-react'
import type { Device, DeviceType } from '../api/types'
import { DEVICE_TYPE_OPTIONS, deviceExtras, deviceMeta, isTailnet, osLabel, typeHintText } from '../lib/deviceMeta'

interface RenameDialogProps {
  device: Device | null
  saving?: boolean
  liveUpdateFailed?: boolean
  onCancel: () => void
  onSave: (device: Device, patch: { name: string; note: string; type: DeviceType }) => void
}

/** Small dark-glass modal for editing a device's friendly name, note and type. */
export function RenameDialog({ device, saving, liveUpdateFailed, onCancel, onSave }: RenameDialogProps) {
  const [name, setName] = useState('')
  const [note, setNote] = useState('')
  const [type, setType] = useState<DeviceType>('unknown')

  useEffect(() => {
    if (device) {
      setName(device.name ?? '')
      setNote(device.note ?? '')
      setType(device.type ?? 'unknown')
    }
  }, [device])

  useEffect(() => {
    if (!device) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onCancel()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [device, onCancel])

  if (!device) return null

  return (
    <div
      className="fixed inset-0 z-[900] flex items-center justify-center bg-black/55 p-4 backdrop-blur-sm"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onCancel()
      }}
      role="dialog"
      aria-modal="true"
      aria-label="编辑设备"
    >
      <form
        className="glass-strong max-h-[calc(100dvh-1rem)] w-full max-w-[min(440px,calc(100vw-1rem))] overflow-y-auto rounded-2xl p-5"
        onSubmit={(e) => {
          e.preventDefault()
          onSave(device, { name: name.trim(), note: note.trim(), type })
        }}
      >
        <div className="mb-1 text-[14px] font-semibold text-slate-100">编辑设备</div>
        <div className="mb-4 font-mono text-[11px] text-slate-500">
          {device.mac ? `${device.mac} · ` : ''}
          {device.ip || '无 IP'}
          {isTailnet(device) ? ` · Tailscale${osLabel(device.os) ? ` · ${osLabel(device.os)}` : ''}` : ''}
        </div>

        <label className="mb-3 block">
          <span className="mb-1.5 block text-[11.5px] text-slate-400">名称</span>
          <input
            autoFocus
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder={device.hostname || device.ip}
            className="w-full rounded-xl border border-white/10 bg-white/[0.04] px-3 py-2 text-[13px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-cyan-300/50 focus:bg-white/[0.06]"
          />
        </label>

        <label className="mb-3 block">
          <span className="mb-1.5 block text-[11.5px] text-slate-400">备注</span>
          <textarea
            value={note}
            onChange={(e) => setNote(e.target.value)}
            rows={2}
            placeholder="这设备是干嘛的？"
            className="w-full resize-none rounded-xl border border-white/10 bg-white/[0.04] px-3 py-2 text-[13px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-cyan-300/50 focus:bg-white/[0.06]"
          />
        </label>

        <label className="mb-4 block">
          <span className="mb-1.5 flex items-center gap-1.5 text-[11.5px] text-slate-400">
            <Tag size={12} /> 设备类型
            {device.type_source === 'manual' && (
              <span className="rounded bg-cyan-400/15 px-1.5 py-px text-[9.5px] text-cyan-200">已手动指定</span>
            )}
            {(!device.type_source || device.type_source === 'auto') && (
              <span className="text-[10px] text-slate-600">自动推断，修改后将固定</span>
            )}
          </span>
          <select
            value={type}
            onChange={(e) => setType(e.target.value as DeviceType)}
            className="w-full rounded-xl border border-white/10 bg-ink-800 px-3 py-2 text-[13px] text-slate-200 outline-none focus:border-cyan-300/50"
          >
            {DEVICE_TYPE_OPTIONS.map((t) => (
              <option key={t} value={t}>
                {deviceMeta(t).label}
              </option>
            ))}
          </select>
          {(() => {
            const hint = typeHintText(device)
            const extras = deviceExtras(device)
            if (!hint && extras.length === 0) return null
            return (
              <span className="mt-1.5 block text-[10.5px] leading-relaxed text-slate-500">
                {hint && <span className="block">当前类型依据：{hint}</span>}
                {extras.length > 0 && <span className="block text-slate-600">{extras.join(' · ')}</span>}
              </span>
            )
          })()}
        </label>

        {liveUpdateFailed && (
          <div className="mb-3 rounded-lg border border-amber-300/20 bg-amber-400/10 px-3 py-2 text-[11.5px] text-amber-200">
            后端不可达：修改仅保存在本页内存中（演示模式）。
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
            disabled={saving}
            className="rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 shadow-[0_0_20px_-4px_rgba(34,211,238,0.7)] transition-opacity hover:opacity-90 disabled:opacity-50"
          >
            {saving ? '保存中…' : '保存'}
          </button>
        </div>
      </form>
    </div>
  )
}
