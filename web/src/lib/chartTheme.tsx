import type { ReactNode } from 'react'
import type { TooltipProps } from 'recharts'
import { mmddhhmm } from './phase2'

/** Chart series colors validated against the dark chart surface (#0b1220). */
export const CHART_COLORS = {
  avg: '#338ced',
  max: '#e76624',
  min: '#00a888',
  loss: '#eb6263',
  ok: '#00a888',
  dns: '#338ced',
  speed: '#338ced',
  /** Upload speed series (teal-green, paired with the blue download bar). */
  speedUp: '#14b8a6',
  /** Upload failure marker (amber, distinct from the red download-failure bar). */
  speedUpFail: '#fbbf24',
  grid: 'rgb(148 163 184 / 0.14)',
  axis: '#64748b',
  text: '#94a3b8',
}

export const AXIS_TICK = { fill: CHART_COLORS.axis, fontSize: 10 }

export interface TooltipRow {
  label: string
  value: string
  color?: string
}

/** Shared dark-glass tooltip shell used by all charts. */
export function GlassTooltip({
  title,
  rows,
  footer,
}: {
  title: string
  rows: TooltipRow[]
  footer?: string
}) {
  return (
    <div className="glass-strong rounded-xl px-3 py-2 text-[11px] shadow-[0_16px_40px_-12px_rgba(0,0,0,0.9)]">
      <div className="mb-1 font-mono text-[10px] text-slate-400">{title}</div>
      {rows.map((r) => (
        <div key={r.label} className="flex items-center gap-2 whitespace-nowrap leading-5">
          {r.color && <span className="h-1.5 w-1.5 shrink-0 rounded-full" style={{ background: r.color }} />}
          <span className="text-slate-400">{r.label}</span>
          <span className="ml-auto pl-3 font-mono text-slate-100">{r.value}</span>
        </div>
      ))}
      {footer && <div className="mt-1 max-w-[220px] text-[10px] leading-snug text-rose-300">{footer}</div>}
    </div>
  )
}

/** Builds a Recharts tooltip content that maps a data point to rows. */
export function makeTooltip(
  map: (p: Record<string, unknown>) => { title?: string; rows: TooltipRow[]; footer?: string } | null,
) {
  return function ChartTooltip({ active, payload }: TooltipProps<number, string>): ReactNode {
    if (!active || !payload || payload.length === 0) return null
    const raw = payload[0]?.payload as Record<string, unknown> | undefined
    if (!raw) return null
    const info = map(raw)
    if (!info) return null
    return <GlassTooltip title={info.title ?? mmddhhmm(raw.ts as number | undefined)} rows={info.rows} footer={info.footer} />
  }
}
