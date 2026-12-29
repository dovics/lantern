import { Globe, Link2, Monitor, RefreshCw, Unlink, Waypoints } from 'lucide-react'
import type { Device } from '../api/types'
import type { MenuItem } from './ContextMenu'
import { deviceTitle, isTailnet } from '../lib/deviceMeta'
import {
  findLinkedLan,
  linkAutoLabel,
  linkConfidenceLabel,
  linkableLanDevices,
  tailnetDeviceFor,
} from '../lib/deviceLinks'

export interface LinkMenuCallbacks {
  /** Show another device's history/detail without changing the primary record. */
  onViewDevice: (device: Device) => void
  onUnlink?: (lan: Device, tailnet: Device) => void
  onLinkTailnet?: (tailnet: Device, lan: Device) => void
  onRestoreAuto?: (tailnet: Device) => void
}

/**
 * Builds the LAN ↔ Tailscale link section of a device context menu (both the
 * topology canvas and the device list reuse this). Returns [] when links are
 * unavailable on the current backend or the device has nothing link-related.
 */
export function buildLinkMenuItems(
  device: Device,
  devices: Device[],
  linksAvailable: boolean,
  cb: LinkMenuCallbacks,
): MenuItem[] {
  if (!linksAvailable) return []
  const items: MenuItem[] = []
  const tailnet = tailnetDeviceFor(device, devices)
  // For a merged LAN primary the LAN's own `link` describes the pair; for a
  // persisted tailnet record the record's own `link` is authoritative.
  const link = device.link ?? tailnet?.link
  // 本机: the LAN ↔ tailnet pair is the same host (source "self"); manual
  // relink / unlink / restore-auto are rejected by the backend, so only the
  // informational + view entries are offered.
  const selfPair = device.is_self === true || tailnet?.is_self === true || link?.source === 'self'

  // --- Linked pair (merged view) ---
  if (link) {
    const linkedLan = !isTailnet(device) ? device : (findLinkedLan(device, devices) ?? null)
    items.push({
      id: 'link-info',
      label: `关联依据：${linkAutoLabel(link.source)}${link.reason ? ` · ${link.reason}` : ''}`,
      icon: Link2,
      hint: linkConfidenceLabel(link.confidence) ? `${linkConfidenceLabel(link.confidence)}置信度` : undefined,
      disabled: true,
    })
    if (!isTailnet(device) && tailnet) {
      items.push({
        id: 'link-view-tailnet',
        label: '查看 Tailscale 记录',
        icon: Waypoints,
        hint: tailnet.ip || undefined,
        onSelect: () => cb.onViewDevice(tailnet),
      })
    }
    if (isTailnet(device) && linkedLan) {
      items.push({
        id: 'link-view-lan',
        label: '查看局域网记录',
        icon: Monitor,
        hint: linkedLan.ip || undefined,
        onSelect: () => cb.onViewDevice(linkedLan),
      })
    }
    if (selfPair) return items
    if (tailnet) {
      // Manual override: pick another LAN device (link replaces conflicts).
      const lans = linkableLanDevices(devices)
      items.push({
        id: 'link-relink',
        label: '改关联到局域网设备…',
        icon: Globe,
        disabled: !cb.onLinkTailnet || lans.length === 0,
        children: lans.map((lan) => ({
          id: `link-relink-${lan.id}`,
          label: `${deviceTitle(lan)} · ${lan.ip}`,
          hint: tailnet.link?.linked_device_id === lan.id ? '当前' : lan.link ? '将替换现有' : undefined,
          onSelect: () => cb.onLinkTailnet?.(tailnet, lan),
        })),
      })
    }
    if (linkedLan && tailnet) {
      items.push({
        id: 'link-unlink',
        label: '解除关联',
        icon: Unlink,
        danger: true,
        separatorBefore: true,
        disabled: !cb.onUnlink,
        hint: '不再自动关联',
        onSelect: () => cb.onUnlink?.(linkedLan, tailnet),
      })
    }
    if (tailnet?.link_blocked) {
      items.push({
        id: 'link-restore-auto',
        label: '恢复自动关联',
        icon: RefreshCw,
        hint: '已手动解除',
        disabled: !cb.onRestoreAuto,
        onSelect: () => cb.onRestoreAuto?.(tailnet),
      })
    }
    return items
  }

  // --- Unlinked tailnet device: manual link / restore auto ---
  if (isTailnet(device)) {
    if (device.is_self === true) return items
    const lans = linkableLanDevices(devices)
    items.push({
      id: 'link-to-lan',
      label: '关联到局域网设备…',
      icon: Link2,
      disabled: !cb.onLinkTailnet || lans.length === 0,
      hint: lans.length === 0 ? '无可用局域网设备' : undefined,
      children: lans.map((lan) => ({
        id: `link-to-lan-${lan.id}`,
        label: `${deviceTitle(lan)} · ${lan.ip}`,
        hint: lan.link ? '将替换现有' : undefined,
        onSelect: () => cb.onLinkTailnet?.(device, lan),
      })),
    })
    if (device.link_blocked) {
      items.push({
        id: 'link-restore-auto',
        label: '恢复自动关联',
        icon: RefreshCw,
        separatorBefore: true,
        hint: '已手动解除',
        disabled: !cb.onRestoreAuto,
        onSelect: () => cb.onRestoreAuto?.(device),
      })
    }
  }
  return items
}
