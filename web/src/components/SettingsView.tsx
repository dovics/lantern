import { useState } from 'react'
import { Database, Globe, Info, Server, Wifi } from 'lucide-react'
import type { HealthResponse } from '../api/types'

interface SettingsViewProps {
  health: HealthResponse | undefined
  healthError: boolean
  demo: boolean
}

/** Placeholder settings page: shows live runtime facts and planned options. */
export function SettingsView({ health, healthError, demo }: SettingsViewProps) {
  const [pollInterval, setPollInterval] = useState('30')
  const [ddnsEnabled, setDdnsEnabled] = useState(false)
  const [savedHint, setSavedHint] = useState(false)

  return (
    <div className="h-full overflow-auto">
      <div className="mx-auto flex max-w-[860px] flex-col gap-4 pb-6">
        <div className="glass rounded-2xl p-5">
          <div className="mb-4 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
            <Server size={16} className="text-cyan-300" />
            运行状态
          </div>
          <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
            <InfoTile
              icon={Wifi}
              label="后端状态"
              value={healthError || demo ? '不可达 / 演示' : health?.status === 'ok' ? '正常' : '降级'}
              tone={healthError || demo ? 'warn' : 'ok'}
            />
            <InfoTile icon={Database} label="SQLite" value={health?.db ?? '—'} tone={health?.db === 'ok' ? 'ok' : 'warn'} />
            <InfoTile icon={Globe} label="SSE 订阅者" value={String(health?.subscribers ?? '—')} />
            <InfoTile
              icon={Info}
              label="运行时长"
              value={health ? formatUptime(health.uptime_sec) : '—'}
            />
          </div>
        </div>

        <div className="glass rounded-2xl p-5">
          <div className="mb-1 flex items-center gap-2 text-[14px] font-semibold text-slate-100">
            <Wifi size={16} className="text-cyan-300" />
            扫描与通知（占位）
          </div>
          <p className="mb-4 text-[11.5px] text-slate-500">
            以下配置项仅作界面占位，尚未持久化；Phase 1 接入探测调度与公网 IP 监控后生效。
          </p>

          <label className="mb-3 flex items-center justify-between gap-4 rounded-xl border border-white/8 bg-white/[0.03] px-4 py-3">
            <div>
              <div className="text-[12.5px] text-slate-200">探活间隔（秒）</div>
              <div className="text-[11px] text-slate-500">仅对已知设备做精准探活，目标 30–60 秒一轮</div>
            </div>
            <input
              value={pollInterval}
              onChange={(e) => setPollInterval(e.target.value.replace(/\D/g, '').slice(0, 3))}
              className="w-16 rounded-lg border border-white/10 bg-white/[0.04] px-2 py-1.5 text-center font-mono text-[12px] text-slate-200 outline-none focus:border-cyan-300/40"
            />
          </label>

          <label className="mb-4 flex items-center justify-between gap-4 rounded-xl border border-white/8 bg-white/[0.03] px-4 py-3">
            <div>
              <div className="text-[12.5px] text-slate-200">公网 IP 变化提醒 + DDNS</div>
              <div className="text-[11px] text-slate-500">通过 UPnP 读取公网 IP，变化时写入通知中心</div>
            </div>
            <button
              type="button"
              role="switch"
              aria-checked={ddnsEnabled}
              onClick={() => setDdnsEnabled((v) => !v)}
              className={[
                'relative h-6 w-11 rounded-full transition-colors',
                ddnsEnabled ? 'bg-cyan-400/80' : 'bg-white/12',
              ].join(' ')}
            >
              <span
                className={[
                  'absolute top-0.5 h-5 w-5 rounded-full bg-slate-950 shadow transition-transform',
                  ddnsEnabled ? 'translate-x-[22px]' : 'translate-x-0.5',
                ].join(' ')}
              />
            </button>
          </label>

          <div className="flex items-center justify-end gap-3">
            {savedHint && <span className="text-[11.5px] text-emerald-300">已记录（占位，不持久化）</span>}
            <button
              type="button"
              onClick={() => {
                setSavedHint(true)
                window.setTimeout(() => setSavedHint(false), 2000)
              }}
              className="rounded-xl bg-gradient-to-r from-cyan-400 to-blue-500 px-4 py-2 text-[12.5px] font-semibold text-slate-950 hover:opacity-90"
            >
              保存（占位）
            </button>
          </div>
        </div>

        <div className="glass rounded-2xl p-5 text-[11.5px] leading-relaxed text-slate-500">
          <div className="mb-1 text-[12.5px] font-medium text-slate-300">关于 LANtern</div>
          家庭局域网感知与网络健康工具 · Go 单二进制 + 内嵌 React 前端 + SQLite。
          通知走站内通知中心（SSE），不接入 Slack / 邮件。
        </div>
      </div>
    </div>
  )
}

function InfoTile({
  icon: Icon,
  label,
  value,
  tone,
}: {
  icon: typeof Wifi
  label: string
  value: string
  tone?: 'ok' | 'warn'
}) {
  return (
    <div className="rounded-xl border border-white/8 bg-white/[0.03] px-3.5 py-3">
      <div className="flex items-center gap-1.5 text-[10px] tracking-wider text-slate-500 uppercase">
        <Icon size={11} />
        {label}
      </div>
      <div
        className={[
          'mt-1.5 font-mono text-[13px] font-medium',
          tone === 'ok' ? 'text-emerald-300' : tone === 'warn' ? 'text-amber-300' : 'text-slate-200',
        ].join(' ')}
      >
        {value}
      </div>
    </div>
  )
}

function formatUptime(sec: number): string {
  if (sec < 60) return `${sec}s`
  if (sec < 3600) return `${Math.floor(sec / 60)}m ${sec % 60}s`
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  return `${h}h ${m}m`
}
