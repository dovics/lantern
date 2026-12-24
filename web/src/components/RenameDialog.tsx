import { useEffect, useState } from 'react'
import type { Device } from '../api/types'

interface RenameDialogProps {
  device: Device | null
  saving?: boolean
  liveUpdateFailed?: boolean
  onCancel: () => void
  onSave: (device: Device, name: string, note: string) => void
}

/** Small dark-glass modal for editing a device's friendly name and note. */
export function RenameDialog({ device, saving, liveUpdateFailed, onCancel, onSave }: RenameDialogProps) {
  const [name, setName] = useState('')
  const [note, setNote] = useState('')

  useEffect(() => {
    if (device) {
      setName(device.name ?? '')
      setNote(device.note ?? '')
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
    >
      <form
        className="glass-strong w-full max-w-[420px] rounded-2xl p-5"
        onSubmit={(e) => {
          e.preventDefault()
          onSave(device, name.trim(), note.trim())
        }}
      >
        <div className="mb-1 text-[14px] font-semibold text-slate-100">编辑设备</div>
        <div className="mb-4 font-mono text-[11px] text-slate-500">
          {device.mac} · {device.ip || '无 IP'}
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

        <label className="mb-4 block">
          <span className="mb-1.5 block text-[11.5px] text-slate-400">备注</span>
          <textarea
            value={note}
            onChange={(e) => setNote(e.target.value)}
            rows={2}
            placeholder="这设备是干嘛的？"
            className="w-full resize-none rounded-xl border border-white/10 bg-white/[0.04] px-3 py-2 text-[13px] text-slate-100 outline-none placeholder:text-slate-600 focus:border-cyan-300/50 focus:bg-white/[0.06]"
          />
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
