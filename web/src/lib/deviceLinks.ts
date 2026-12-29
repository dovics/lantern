import type { Device, DeviceLink, DeviceLinkSource } from '../api/types'
import { isTailnet } from './deviceMeta'

/** Chinese label for a link source (how the backend matched the pair). */
export function linkSourceLabel(source: string | undefined | null): string {
  switch (source) {
    case 'auto_cur_addr':
      return '直连 IP'
    case 'auto_hostname':
      return '主机名'
    case 'auto_similar':
      return '相似特征'
    case 'manual':
      return '手动关联'
    case 'self':
      return '同一主机（本机）'
    default:
      return source || '未知'
  }
}

/** Full Chinese label for a link source including its kind, e.g. "自动 · 直连 IP（192.168.1.49:41641）". */
export function linkAutoLabel(source: string | undefined | null): string {
  if (source === 'manual') return '手动关联'
  // The self LAN↔tailnet pair is not an auto-detected link — it is the same host.
  if (source === 'self') return '同一主机（本机）'
  return `自动 · ${linkSourceLabel(source)}`
}

export function linkConfidenceLabel(confidence: string | undefined | null): string {
  if (confidence === 'strong') return '强'
  if (confidence === 'weak') return '弱'
  return confidence || ''
}

/** Human-readable link explanation: "自动 · 直连 IP · 强 · reason". */
export function linkDescription(link: DeviceLink | undefined | null): string {
  if (!link) return ''
  const conf = linkConfidenceLabel(link.confidence)
  return [linkAutoLabel(link.source), conf ? `${conf}置信度` : '', link.reason].filter(Boolean).join(' · ')
}

/** True when the device is a LAN device carrying a link to a tailnet device. */
export function lanLinkTarget(d: Device | undefined | null): DeviceLink | null {
  if (!d || isTailnet(d)) return null
  if (!d.link || !d.link.linked_device_id) return null
  return d.link
}

/**
 * Finds the linked tailnet device record for a LAN device.
 * Prefers the tailnet device whose own `link` points back (authoritative),
 * falling back to the embedded `link.linked_device` summary.
 */
export function findLinkedTailnet(lan: Device, all: Device[]): Device | null {
  const link = lanLinkTarget(lan)
  if (!link) return null
  const direct = all.find((d) => d.id === link.linked_device_id && isTailnet(d))
  if (direct) return direct
  // Fallback: a tailnet device whose link points at this LAN device.
  return all.find((d) => isTailnet(d) && d.link?.linked_device_id === lan.id) ?? null
}

/** Finds the linked LAN device record for a tailnet device. */
export function findLinkedLan(tailnet: Device, all: Device[]): Device | null {
  const link = tailnet.link
  if (!link || !link.linked_device_id) return null
  const direct = all.find((d) => d.id === link.linked_device_id && !isTailnet(d))
  if (direct) return direct
  return all.find((d) => !isTailnet(d) && d.link?.linked_device_id === tailnet.id) ?? null
}

/** True when the LAN device has a linking tailnet record to merge with. */
export function isMergedLan(lan: Device, all: Device[]): boolean {
  if (isTailnet(lan)) return false
  if (!lan.link) return false
  // Trust the link even if the other record is momentarily missing from the list.
  return Boolean(lan.link.linked_device_id) || all.some((d) => isTailnet(d) && d.link?.linked_device_id === lan.id)
}

/**
 * The tailnet record that should be hidden from lists/topology because it is
 * merged into a LAN device. Only hides a tailnet device when its linked LAN
 * counterpart exists in `all` (otherwise it stays visible standalone).
 */
export function mergedTailnetIds(all: Device[]): Set<number> {
  const out = new Set<number>()
  for (const d of all) {
    if (!isTailnet(d)) continue
    const link = d.link
    if (!link || !link.linked_device_id) continue
    const lan = all.find((x) => x.id === link.linked_device_id && !isTailnet(x))
    if (lan) out.add(d.id)
  }
  return out
}

/** LAN devices eligible as manual link targets for a tailnet device (excludes the gateway, self and merged secondaries). */
export function linkableLanDevices(all: Device[]): Device[] {
  return all
    .filter((d) => !isTailnet(d) && !d.is_gateway && !d.is_self && d.merged_into == null)
    .sort((a, b) => a.ip.localeCompare(b.ip, undefined, { numeric: true }))
}

/** Picks the tailnet device id used as a link key for API calls. */
export function tailnetIdFor(device: Device, all: Device[]): number | null {
  if (isTailnet(device)) return device.id
  const linked = findLinkedTailnet(device, all)
  if (linked) return linked.id
  return device.link?.linked_device_id ?? null
}

/**
 * Tailnet record relevant to `device` for link actions: the device itself for
 * tailnet records, or the merged tailnet record for a linked LAN device.
 */
export function tailnetDeviceFor(device: Device, all: Device[]): Device | null {
  if (isTailnet(device)) return device
  return findLinkedTailnet(device, all)
}

/**
 * Finds the device that should be focused/highlighted for `deviceId` on the
 * combined topology: a linked tailnet device maps to its LAN primary record;
 * a linked LAN device maps to itself; unlinked devices map to themselves.
 */
export function combinedFocusTarget(deviceId: number, all: Device[]): number | null {
  const target = all.find((d) => d.id === deviceId)
  if (!target) return null
  if (isTailnet(target) && target.link?.linked_device_id) {
    const lan = all.find((d) => d.id === target.link?.linked_device_id && !isTailnet(d))
    if (lan) return lan.id
  }
  return target.id
}

/** True when the backend supports links (at least one device carries a link /
 * blocked flag, or the device-links endpoint answered successfully). */
export function linksFeatureAvailable(devices: Device[], linksEndpointOk: boolean): boolean {
  return linksEndpointOk || devices.some((d) => d.link != null || d.link_blocked === true)
}

export type { DeviceLinkSource }
