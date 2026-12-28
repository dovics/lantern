import type { Device } from '../api/types'
import { deviceExtras, deviceTitle, isSelf, isTailnet, typeHintText } from './deviceMeta'

/**
 * Pure card-size estimator for topology layout.
 *
 * The rendered `DeviceNode` card width is fixed at 224px (NODE_W); its height
 * depends on which rows are visible: the title (1–2 wrapped lines), the badge
 * row (wraps up to 2 lines), the primary IP row, the second (Tailscale) IP row
 * on dual-network cards, merged-member IPs, MAC / MagicDNS line, the vendor/OS
 * line, the type-basis or extras line, and the bottom stats block. Layout code
 * (grid gaps, fan clearance, bezier avoidance, overlap self-checks) needs a
 * height per node BEFORE render, so this mirrors the DeviceNode row structure
 * with a small safety margin and conservative text widths.
 *
 * Keep in sync with `web/src/components/DeviceNode.tsx`.
 */

export const CARD_W = 224 // must equal layout.ts NODE_W
const CARD_PADDING_X = 14 // px-3.5
const CARD_PADDING_Y = 12 // py-3
const ICON_COL = 44 // h-11 w-11
const ICON_GAP = 10 // gap-2.5
/** Usable width for the title / badges / text column. */
const COL_W = CARD_W - 2 * CARD_PADDING_X - ICON_COL - ICON_GAP // 142

/** Rough glyph advance: CJK / full-width chars are square, ASCII ~0.55em. */
function textWidth(text: string, fontSizePx: number): number {
  let w = 0
  for (const ch of text) {
    const code = ch.codePointAt(0) ?? 0
    w += code > 0x2e7f ? fontSizePx : fontSizePx * 0.55
  }
  return w
}

/** Number of lines a text block wraps to in `width` px (1..maxLines). */
function wrapLines(text: string, fontSizePx: number, width: number, maxLines: number): number {
  if (!text) return 1
  const w = textWidth(text, fontSizePx)
  if (w <= width) return 1
  return Math.min(maxLines, Math.ceil(w / width))
}

function titleFontSize(title: string): number {
  if (title.length > 36) return 10.5
  if (title.length > 26) return 12
  return 13
}

function titleLines(title: string): number {
  const fontSize = titleFontSize(title)
  return wrapLines(title, fontSize, COL_W - Math.floor(fontSize * 0.55), title.length > 36 ? 4 : 2)
}

const CHIP_FONT = 9.5
const CHIP_PAD = 12 // px-1.5 both sides
const CHIP_GAP = 4 // gap-1
const CHIP_ICON = 15 // icon 9px + gap-0.5

function badgeLines(chips: { text: string; icon?: boolean }[]): number {
  if (chips.length === 0) return 0
  let lines = 1
  let cur = 0
  for (const c of chips) {
    const w = textWidth(c.text, CHIP_FONT) + CHIP_PAD + (c.icon ? CHIP_ICON : 0)
    const next = cur === 0 ? w : cur + CHIP_GAP + w
    if (next > COL_W - 2 && cur > 0) {
      lines++
      cur = w
    } else {
      cur = next
    }
  }
  return lines
}

export interface CardMetricsInput {
  device: Device
  /** Linked tailnet record folded into this LAN card (combined / board). */
  mergedTailnet?: Device | null
  /** Merged random-MAC members (IP / random-MAC flags drive badge + IP rows). */
  mergedMembers?: { ip?: string; isRandomMac?: boolean }[]
  /** Tailscale tab: linked LAN merge group name chip. */
  linkedGroupName?: string
}

/**
 * Conservative rendered card height (flow px) for one `DeviceNode`.
 * Matches the measured height within ~+4px (never underestimates), so layout
 * gaps / bezier avoidance / overlap self-checks stay valid as cards grow.
 */
export function estimateCardHeight(input: CardMetricsInput): number {
  const { device, mergedTailnet, mergedMembers, linkedGroupName } = input
  const merged = mergedTailnet ?? null
  const members = mergedMembers ?? []
  const hasMembers = members.length > 0
  const hasRandomMember = members.some((m) => m.isRandomMac)
  const tailnet = isTailnet(device)
  const title = deviceTitle(device)
  const typeHint = typeHintText(device)
  const extras = deviceExtras(device)
  const memberIps = members.map((m) => m.ip).filter(Boolean)

  const linkedLanPeer = tailnet && !merged ? device.link?.linked_device ?? null : null
  const linkedLanIp = linkedLanPeer && linkedLanPeer.network !== 'tailnet' ? linkedLanPeer.ip || '' : ''
  const lanIp = tailnet && !merged ? linkedLanIp : device.ip || ''
  const tailnetIp = merged ? merged.ip || '' : tailnet ? device.ip || '' : ''
  const primaryIsLan = !tailnet || Boolean(merged)

  const chips: { text: string; icon?: boolean }[] = []
  if (device.is_gateway) chips.push({ text: '网关' })
  // 本机 badge (LAN host row, tailnet row or the self-linked dual-network card).
  if (isSelf(device) || isSelf(merged) || device.link?.source === 'self') chips.push({ text: '本机' })
  if (tailnet) chips.push({ text: 'Tailscale' })
  if (merged) chips.push({ text: 'Tailscale', icon: true })
  if (hasMembers) chips.push({ text: `×${members.length + 1}${hasRandomMember ? ' · 随机 MAC' : ''}`, icon: true })
  if (linkedGroupName && !hasMembers) chips.push({ text: linkedGroupName, icon: true })

  // Text column height (measured px; icon column is 44px max).
  const tLines = titleLines(title)
  const tFs = titleFontSize(title)
  const titleH = tLines * (tFs === 13 ? 17.9 : tFs === 12 ? 16.5 : 13.2)
  const bLines = badgeLines(chips)
  const badgeH = bLines > 0 ? 4 + 16 * bLines + (bLines - 1) * 1 : 0
  const ipRows = (primaryIsLan || tailnetIp ? 1 : 0) + (primaryIsLan && tailnetIp ? 1 : 0) + (!primaryIsLan && lanIp ? 1 : 0)
  const ipH = ipRows * (4 + 16.5)
  const memberIpsH = hasMembers && memberIps.length > 0 ? 4 + 15 : 0
  const macRowH = device.mac ? 2 + 15 : tailnet && device.tailnet_dns_name ? 2 + 15 : 0
  const orgH = 16
  const hintH = typeHint || extras.length > 0 ? 4 + 15 : 0
  const colH = titleH + badgeH + ipH + memberIpsH + macRowH + orgH + hintH

  const PADDING_Y = 2 * CARD_PADDING_Y // 24
  const BORDER = 2
  const BOTTOM = 10 + 46 // mt-2.5 + stats block
  const SAFETY = 4
  return Math.ceil(PADDING_Y + Math.max(ICON_COL, colH) + BOTTOM + BORDER + SAFETY)
}

/** Height for a plain/tailnet-only device card (no merge-group info). */
export function deviceCardHeight(device: Device, opts: { linkedGroupName?: string } = {}): number {
  return estimateCardHeight({ device, linkedGroupName: opts.linkedGroupName })
}
