/**
 * "本机" badge: marks the LANtern host itself (LAN + Tailscale rows carry
 * `is_self: true`). Styled like the 网关 / Tailscale tags but in amber so it
 * stands out at the top of the device list and on topology cards.
 */
export function SelfBadge({ className = '' }: { className?: string }) {
  return (
    <span
      data-testid="self-badge"
      title="LANtern 运行所在主机（本机）· 不可删除 · 不支持 Wake-on-LAN"
      aria-label="本机"
      className={[
        'inline-flex shrink-0 items-center rounded bg-amber-400/15 px-1.5 py-px text-[9.5px] font-semibold text-amber-200 ring-1 ring-amber-300/35',
        className,
      ].join(' ')}
    >
      本机
    </span>
  )
}
