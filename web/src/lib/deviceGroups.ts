import type { Device, DeviceLink, DeviceMerge, DeviceSummary, DeviceType } from '../api/types'
import { deviceTitle, isRandomMacVendor, isTailnet } from './deviceMeta'

/**
 * One secondary LAN record inside a merge group (either the full Device from
 * `/api/devices` or the compact summary from `primary.merged_devices`).
 */
export interface GroupMember {
  id: number
  /** Full LAN device record when present in the device list. */
  device: Device | null
  /** Summary embedded on the primary record (may be the only source). */
  summary: DeviceSummary | null
  ip: string
  mac: string
  hostname: string
  name: string
  online: boolean
  type: DeviceType
  vendor?: string
  os?: string
  model?: string
  services?: string[]
  /** Tailnet record linked to this member (if any). */
  tailnet: Device | null
  /** Locally-administered (randomized) MAC address. */
  isRandomMac: boolean
  merge_source?: string
  merge_confidence?: string
  merge_reason?: string
  merge_blocked?: boolean
}

/**
 * View-model unit rendered as ONE device row / topology node: a primary LAN
 * device + all merged random-MAC members + any linked tailnet record(s).
 * Tailnet-only (unlinked) records form a single-element group too.
 */
export interface DeviceGroup {
  /** stable key (primary LAN id or tailnet id) */
  key: string
  /** primary display device: LAN primary, or the tailnet record for tailnet-only */
  device: Device
  /** secondary LAN members (empty for standalone / tailnet-only groups) */
  members: GroupMember[]
  /** linked tailnet record(s) folded into this group (primary first) */
  tailnets: Device[]
  /** primary linked tailnet record, if any */
  tailnet: Device | null
  /** active link info for the group (LAN side link preferred) */
  link: DeviceLink | null
  /** actual LAN device record the link points at (primary or a merged member) */
  linkLan: Device
  /** all LAN record ids in the group (primary first) */
  lanIds: number[]
  /** every underlying device id (LAN records + linked tailnets) */
  deviceIds: number[]
  /** full underlying Device records (LAN members + linked tailnets) */
  allDevices: Device[]
  /** distinct LAN IPs, primary first, then member IPs */
  ips: string[]
  /** primary display IP */
  displayIp: string
  /** aggregated online state (merge group: any LAN member online) */
  online: boolean
  /** online considering the linked tailnet record too (filters) */
  anyOnline: boolean
  isMergedGroup: boolean
  isLinked: boolean
  isTailnetOnly: boolean
  /** true when a manual split (manual_blocked) involves this group */
  mergeBlocked: boolean
  /** manual-split records touching this group */
  blockedPairs: DeviceMerge[]
  mergeReason?: string
  mergeSource?: string
  mergeConfidence?: string
}

/** True when the MAC's locally-administered bit is set (randomized / private MAC). */
export function macIsLocallyAdministered(mac: string | undefined | null): boolean {
  const m = /^([0-9a-fA-F]{2})/.exec((mac ?? '').trim())
  if (!m) return false
  const first = parseInt(m[1], 16)
  return Number.isFinite(first) && (first & 0x02) !== 0
}

/** Heuristic: random / private Wi-Fi MAC (vendor label or local-admin bit). */
export function isRandomMacDevice(
  d: { mac?: string; vendor?: string } | null | undefined,
): boolean {
  if (!d) return false
  if (isRandomMacVendor(d.vendor)) return true
  return macIsLocallyAdministered(d.mac)
}

/** Chinese label for a merge source (how the backend matched the pair). */
export function mergeSourceLabel(source: string | undefined | null): string {
  if (!source) return '自动合并'
  const s = source.toLowerCase()
  if (s === 'manual') return '手动合并'
  if (s.includes('model') && s.includes('hostname')) return '型号 + 主机名一致'
  if (s.includes('model') && s.includes('service')) return '型号 + 服务一致'
  if (s.includes('hostname') && s.includes('service')) return '主机名 + 服务一致'
  if (s.includes('model')) return s.includes('mdns') ? 'mDNS 型号一致' : '型号一致'
  if (s.includes('hostname')) return '主机名一致'
  if (s.includes('mdns')) return 'mDNS 线索'
  if (s.includes('vendor')) return '厂商一致'
  if (s.includes('ip')) return 'IP 线索'
  if (s.includes('name')) return '名称相似'
  return source
}

/** Full Chinese label for a merge source including its kind, e.g. "自动 · mDNS 型号一致". */
export function mergeAutoLabel(source: string | undefined | null): string {
  if (source === 'manual') return '手动合并'
  if (!source) return '自动合并'
  return `自动 · ${mergeSourceLabel(source)}`
}

export function mergeConfidenceLabel(confidence: string | undefined | null): string {
  if (confidence === 'strong') return '强'
  if (confidence === 'weak') return '弱'
  if (confidence === 'medium') return '中'
  return confidence || ''
}

/** Human-readable explanation for one merged member. */
export function mergeDescription(
  m: Pick<GroupMember, 'merge_source' | 'merge_confidence' | 'merge_reason'> | null | undefined,
): string {
  if (!m) return ''
  const conf = mergeConfidenceLabel(m.merge_confidence)
  return [mergeAutoLabel(m.merge_source), conf ? `${conf}置信度` : '', m.merge_reason].filter(Boolean).join(' · ')
}

export function memberTitle(m: Pick<GroupMember, 'name' | 'hostname' | 'ip' | 'mac'>): string {
  return m.name || m.hostname || m.ip || m.mac || '未知设备'
}

/** Ids of LAN devices that are merged into another (secondary) device. */
export function mergedSecondaryIds(all: Device[]): Set<number> {
  const out = new Set<number>()
  for (const d of all) {
    if (isTailnet(d)) continue
    if (d.merged_into != null) out.add(d.id)
    if (Array.isArray(d.merged_devices)) {
      for (const s of d.merged_devices) {
        if (s && typeof s.id === 'number' && s.id !== d.id) out.add(s.id)
      }
    }
  }
  return out
}

/** True when the backend exposes any merge fields or the merges endpoint answered. */
export function mergesFeatureAvailable(devices: Device[], mergesEndpointOk: boolean): boolean {
  if (mergesEndpointOk) return true
  return devices.some(
    (d) =>
      d.merged_into != null ||
      (Array.isArray(d.merged_devices) && d.merged_devices.length > 0) ||
      d.merge_blocked === true ||
      d.group_online != null ||
      d.merge_source != null ||
      d.merge_reason != null,
  )
}

function pairKey(primaryId: number, mergedId: number): string {
  return `${primaryId}->${mergedId}`
}

function buildMember(
  id: number,
  dev: Device | null,
  summary: DeviceSummary | null,
  activePair: DeviceMerge | undefined,
  tailnet: Device | null,
): GroupMember {
  const ip = dev?.ip ?? summary?.ip ?? ''
  const mac = dev?.mac ?? summary?.mac ?? ''
  const hostname = dev?.hostname ?? summary?.hostname ?? ''
  const name = dev?.name ?? summary?.name ?? ''
  const online = Boolean(dev?.online ?? summary?.online ?? false)
  const type = (dev?.type ?? summary?.type ?? 'unknown') as DeviceType
  const vendor = dev?.vendor ?? summary?.vendor
  const os = dev?.os ?? summary?.os
  const model = dev?.model ?? summary?.model
  const services = dev?.services ?? summary?.services
  return {
    id,
    device: dev,
    summary,
    ip,
    mac,
    hostname,
    name,
    online,
    type,
    vendor,
    os,
    model,
    services,
    tailnet,
    isRandomMac: isRandomMacDevice({ mac, vendor }),
    merge_source: summary?.merge_source ?? dev?.merge_source ?? activePair?.source,
    merge_confidence: summary?.merge_confidence ?? dev?.merge_confidence ?? activePair?.confidence,
    merge_reason: summary?.merge_reason ?? dev?.merge_reason ?? activePair?.reason,
    merge_blocked: dev?.merge_blocked,
  }
}

/**
 * Builds merged-device view units from the raw device list.
 *
 * - Primary LAN device = has no `merged_into`; secondaries come from both
 *   `secondary.merged_into` and `primary.merged_devices` summaries.
 * - A tailnet record linked to ANY LAN record of the group (primary or a
 *   merged member) is folded into that group and hidden standalone.
 * - Unlinked tailnet records become tailnet-only groups.
 * - With an older backend (no merge fields) every device is a singleton group.
 */
export function buildDeviceGroups(all: Device[], merges: DeviceMerge[] = []): DeviceGroup[] {
  const lanAll = all.filter((d) => !isTailnet(d))
  const tailAll = all.filter((d) => isTailnet(d))
  const lanById = new Map<number, Device>()
  for (const d of lanAll) lanById.set(d.id, d)

  const activePairs = new Map<string, DeviceMerge>()
  const blockedMerges: DeviceMerge[] = []
  for (const m of merges) {
    if (!m || typeof m.primary_device_id !== 'number' || typeof m.merged_device_id !== 'number') continue
    if (m.manual_blocked) blockedMerges.push(m)
    else activePairs.set(pairKey(m.primary_device_id, m.merged_device_id), m)
  }
  // Fall back to device-embedded merge metadata when the merges list is empty
  // / unavailable (e.g. endpoint 404 but fields present).
  const embeddedPairs = new Map<string, DeviceMerge>()
  for (const d of lanAll) {
    if (d.merged_into == null) continue
    const key = pairKey(d.merged_into, d.id)
    if (activePairs.has(key)) continue
    // Evidence usually lives on the primary's merged_devices summary (or the
    // secondary's own tolerated fields); fall back to "auto" without reason.
    const primaryRec = lanById.get(d.merged_into)
    const sum = Array.isArray(primaryRec?.merged_devices)
      ? primaryRec?.merged_devices?.find((x) => x.id === d.id)
      : undefined
    const source = d.merge_source ?? sum?.merge_source ?? 'auto'
    const confidence = d.merge_confidence ?? sum?.merge_confidence ?? ''
    const reason = d.merge_reason ?? sum?.merge_reason ?? ''
    if (d.merge_source || d.merge_reason || d.merge_confidence || sum) {
      embeddedPairs.set(key, {
        primary_device_id: d.merged_into,
        merged_device_id: d.id,
        source,
        confidence,
        reason,
      })
    }
  }

  // --- secondary -> primary mapping (two sources, first wins, cycle-safe) ---
  const secondaryToPrimary = new Map<number, number>()
  for (const d of lanAll) {
    if (d.merged_into == null || d.merged_into === d.id) continue
    const p = lanById.get(d.merged_into)
    if (!p || p.id === d.id) continue
    if (p.merged_into != null) continue // target is itself a secondary
    secondaryToPrimary.set(d.id, p.id)
  }
  for (const p of lanAll) {
    if (p.merged_into != null) continue
    if (!Array.isArray(p.merged_devices)) continue
    for (const s of p.merged_devices) {
      if (!s || typeof s.id !== 'number' || s.id === p.id) continue
      if (s.network === 'tailnet') continue
      if (secondaryToPrimary.has(s.id) && secondaryToPrimary.get(s.id) !== p.id) continue
      const other = lanById.get(s.id)
      if (other && other.merged_into != null && other.merged_into !== p.id) continue
      if (other && other.id === p.id) continue
      secondaryToPrimary.set(s.id, p.id)
    }
  }

  // --- pre-attach tailnets: linked LAN id -> tailnet ---
  const tailnetForLan = new Map<number, { tailnet: Device; link: DeviceLink }[]>()
  const addTailnetLink = (lanId: number, entry: { tailnet: Device; link: DeviceLink }) => {
    const list = tailnetForLan.get(lanId) ?? []
    if (!list.some((x) => x.tailnet.id === entry.tailnet.id)) list.push(entry)
    tailnetForLan.set(lanId, list)
  }
  for (const t of tailAll) {
    const link = t.link
    if (!link || link.linked_device_id == null) continue
    if (lanById.has(link.linked_device_id)) addTailnetLink(link.linked_device_id, { tailnet: t, link })
  }
  for (const d of lanAll) {
    const link = d.link
    if (!link || link.linked_device_id == null) {
      // Secondary rows may be absent while the primary summary still carries
      // the linked tailnet peer (linked_tailnet_device).
      const sum = d.merged_into != null ? lanById.get(d.merged_into)?.merged_devices : undefined
      const s = Array.isArray(sum) ? sum.find((x) => x.id === d.id) : undefined
      const peer = s?.linked_tailnet_device
      if (peer && tailAll.some((x) => x.id === peer.id)) {
        addTailnetLink(d.id, {
          tailnet: tailAll.find((x) => x.id === peer.id) as Device,
          link: {
            id: -1,
            source: 'auto',
            confidence: 'strong',
            reason: '',
            linked_device_id: peer.id,
            linked_device: peer,
          },
        })
      }
      continue
    }
    const t = tailAll.find((x) => x.id === link.linked_device_id)
    if (t) addTailnetLink(d.id, { tailnet: t, link })
  }

  const groups: DeviceGroup[] = []
  const tailnetUsed = new Set<number>()

  for (const p of lanAll) {
    if (secondaryToPrimary.has(p.id)) continue
    const summaries = new Map<number, DeviceSummary>()
    if (Array.isArray(p.merged_devices)) {
      for (const s of p.merged_devices) {
        if (s && typeof s.id === 'number' && secondaryToPrimary.get(s.id) === p.id) summaries.set(s.id, s)
      }
    }
    const memberIds: number[] = []
    for (const [id, primary] of secondaryToPrimary) {
      if (primary === p.id) memberIds.push(id)
    }
    for (const id of summaries.keys()) {
      if (!memberIds.includes(id)) memberIds.push(id)
    }

    // LAN records in group order: primary first, then members.
    const memberRecords = memberIds
      .map((id) => ({ id, dev: lanById.get(id) ?? null, summary: summaries.get(id) ?? null }))
      .sort((a, b) => {
        const ai = a.dev?.ip ?? a.summary?.ip ?? ''
        const bi = b.dev?.ip ?? b.summary?.ip ?? ''
        return ai.localeCompare(bi, undefined, { numeric: true })
      })
    const lanIds = [p.id, ...memberRecords.map((m) => m.id)]

    // Tailnets linked to any LAN record in the group (primary preferred).
    const groupTailnets: { tailnet: Device; link: DeviceLink; lanId: number }[] = []
    for (const lanId of lanIds) {
      for (const entry of tailnetForLan.get(lanId) ?? []) {
        if (groupTailnets.some((x) => x.tailnet.id === entry.tailnet.id)) continue
        groupTailnets.push({ ...entry, lanId })
        tailnetUsed.add(entry.tailnet.id)
      }
    }
    const primaryLinkEntry = groupTailnets.length > 0 ? groupTailnets[0] : null

    const members: GroupMember[] = memberRecords.map(({ id, dev, summary }) => {
      const pair =
        activePairs.get(pairKey(p.id, id)) ?? embeddedPairs.get(pairKey(p.id, id))
      const ownTail = groupTailnets.find((x) => x.lanId === id)?.tailnet ?? null
      return buildMember(id, dev, summary, pair, ownTail)
    })

    const tailnets = groupTailnets.map((x) => x.tailnet)
    const linkLan: Device =
      (primaryLinkEntry ? lanById.get(primaryLinkEntry.lanId) : null) ?? p
    const link: DeviceLink | null =
      primaryLinkEntry
        ? linkLan.link?.linked_device_id === primaryLinkEntry.tailnet.id
          ? (linkLan.link ?? primaryLinkEntry.link)
          : primaryLinkEntry.link
        : null

    const ips: string[] = []
    for (const ip of [p.ip, ...members.map((m) => m.ip)]) {
      if (ip && !ips.includes(ip)) ips.push(ip)
    }
    const displayIp = p.ip || ips[0] || tailnets[0]?.ip || ''
    const lanOnline =
      p.group_online === true ||
      p.online ||
      members.some((m) => m.online || m.device?.online === true || m.device?.group_online === true)
    const anyOnline = lanOnline || tailnets.some((t) => t.online)
    const blockedPairs = blockedMerges.filter(
      (m) => lanIds.includes(m.primary_device_id) || lanIds.includes(m.merged_device_id),
    )
    const mergeBlocked =
      p.merge_blocked === true ||
      members.some((m) => m.merge_blocked === true || m.device?.merge_blocked === true) ||
      blockedPairs.length > 0
    const firstWithReason = members.find((m) => m.merge_reason || m.merge_source || m.merge_confidence) ?? members[0]

    groups.push({
      key: `lan:${p.id}`,
      device: p,
      members,
      tailnets,
      tailnet: tailnets[0] ?? null,
      link,
      linkLan,
      lanIds,
      deviceIds: [...lanIds, ...tailnets.map((t) => t.id)],
      allDevices: [
        p,
        ...members.map((m) => m.device).filter((d): d is Device => Boolean(d)),
        ...tailnets,
      ],
      ips,
      displayIp,
      online: lanOnline,
      anyOnline,
      isMergedGroup: members.length > 0,
      isLinked: tailnets.length > 0,
      isTailnetOnly: false,
      mergeBlocked,
      blockedPairs,
      mergeReason: firstWithReason?.merge_reason,
      mergeSource: firstWithReason?.merge_source,
      mergeConfidence: firstWithReason?.merge_confidence,
    })
  }

  // --- tailnet-only records (not linked to any existing LAN device) ---
  for (const t of tailAll) {
    if (tailnetUsed.has(t.id)) continue
    const blockedPairs = blockedMerges.filter(
      (m) => m.primary_device_id === t.id || m.merged_device_id === t.id,
    )
    groups.push({
      key: `tailnet:${t.id}`,
      device: t,
      members: [],
      tailnets: [],
      tailnet: null,
      link: null,
      linkLan: t,
      lanIds: [],
      deviceIds: [t.id],
      allDevices: [t],
      ips: t.ip ? [t.ip] : [],
      displayIp: t.ip,
      online: t.online,
      anyOnline: t.online,
      isMergedGroup: false,
      isLinked: false,
      isTailnetOnly: true,
      mergeBlocked: t.merge_blocked === true || blockedPairs.length > 0,
      blockedPairs,
    })
  }

  return groups
}

/** Finds the group containing `deviceId` (primary, merged member or linked tailnet). */
export function groupForDeviceId(
  groups: DeviceGroup[],
  deviceId: number | null | undefined,
): DeviceGroup | null {
  if (deviceId == null) return null
  return groups.find((g) => g.deviceIds.includes(deviceId)) ?? null
}

/** True when the group represents the LANtern host itself (LAN and/or tailnet row). */
export function groupIsSelf(g: Pick<DeviceGroup, 'device' | 'allDevices'> | null | undefined): boolean {
  if (!g) return false
  return g.device.is_self === true || g.allDevices.some((d) => d.is_self === true)
}

/** Node/row anchor id for a raw device id: primary LAN id or tailnet id. */
export function groupAnchorId(groups: DeviceGroup[], deviceId: number): number | null {
  const g = groupForDeviceId(groups, deviceId)
  if (!g) return null
  return g.isTailnetOnly ? g.device.id : g.device.id
}

/** Title for a LAN group used in tailnet hints. */
export function groupTitle(g: DeviceGroup): string {
  return deviceTitle(g.device)
}
