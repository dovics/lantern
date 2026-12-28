import type { Device } from '../api/types'
import type { MenuItem } from './ContextMenu'
import { deviceTitle, isTailnet } from '../lib/deviceMeta'
import {
  groupIsSelf,
  groupTitle,
  memberTitle,
  mergeAutoLabel,
  mergeConfidenceLabel,
  type DeviceGroup,
} from '../lib/deviceGroups'
import { GitMerge, RefreshCw, Split } from 'lucide-react'

export interface MergeMenuCallbacks {
  /** Show another device's history/detail without changing the primary record. */
  onViewDevice: (device: Device) => void
  /** Split a merged member out of its primary (blocks auto re-merge). */
  onUnlinkMerge?: (primary: Device, memberId: number, memberLabel: string) => void
  /** Manually merge `secondary` into `primary` (replaces conflicting merges). */
  onLinkMerge?: (primary: Device, secondary: Device) => void
  /** Clear manual merge overrides involving `device` and recompute. */
  onRestoreAuto?: (device: Device) => void
  /** Clear one exact split block pair and recompute. */
  onRestoreAutoPair?: (primaryId: number, mergedId: number) => void
}

/**
 * Builds the duplicate-device merge section of a device context menu (shared
 * by the topology canvas and the device list). Returns [] when the merge
 * feature is unavailable on the current backend or there is nothing to show.
 */
export function buildMergeMenuItems(
  group: DeviceGroup,
  groups: DeviceGroup[],
  mergesAvailable: boolean,
  cb: MergeMenuCallbacks,
): MenuItem[] {
  if (!mergesAvailable || isTailnet(group.device) || group.isTailnetOnly) return []
  // 本机（LANtern 主机）不参与随机 MAC 自动合并，也不允许手动合并 / 拆分。
  if (groupIsSelf(group)) return []
  // Only LAN groups: candidate targets are other non-gateway, non-self LAN groups.
  const candidates = groups.filter(
    (g) =>
      !g.isTailnetOnly &&
      !isTailnet(g.device) &&
      g.key !== group.key &&
      !g.device.is_gateway &&
      !groupIsSelf(g),
  )
  const candidatesSorted = [...candidates].sort((a, b) =>
    a.displayIp.localeCompare(b.displayIp, undefined, { numeric: true }),
  )
  const primary = group.device
  const hasMembers = group.members.length > 0
  const manualMerge =
    group.mergeSource === 'manual' || group.members.some((m) => m.merge_source === 'manual')
  const hasBlock = group.mergeBlocked || group.blockedPairs.length > 0

  const items: MenuItem[] = []

  if (hasMembers) {
    items.push({
      id: 'merge-info',
      label: `已合并 ${group.members.length} 个随机 MAC 记录`,
      icon: GitMerge,
      hint: group.ips.slice(1).join(' · ') || undefined,
      disabled: true,
    })
    const reasonText = [group.mergeSource, group.mergeConfidence, group.mergeReason]
    if (group.mergeReason || group.mergeSource) {
      items.push({
        id: 'merge-reason',
        label: `合并依据：${mergeAutoLabel(group.mergeSource)}${group.mergeReason ? ` · ${group.mergeReason}` : ''}`,
        hint: mergeConfidenceLabel(group.mergeConfidence) ? `${mergeConfidenceLabel(group.mergeConfidence)}置信度` : undefined,
        disabled: true,
      })
    }
    void reasonText
    items.push({
      id: 'merge-split',
      label: '拆分成员…',
      icon: Split,
      hint: '不再自动合并',
      disabled: !cb.onUnlinkMerge,
      children: group.members.map((m) => ({
        id: `merge-split-${m.id}`,
        label: `${memberTitle(m)} · ${m.ip || m.mac || `#${m.id}`}`,
        hint: [m.isRandomMac ? '随机 MAC' : '', m.online ? '在线' : '离线'].filter(Boolean).join(' · '),
        icon: m.device ? undefined : undefined,
        onSelect: () => cb.onUnlinkMerge?.(primary, m.id, memberTitle(m)),
      })),
    })
    const viewable = group.members.filter((m) => m.device)
    if (viewable.length > 0) {
      items.push({
        id: 'merge-view-member',
        label: '查看成员记录',
        children: viewable.map((m) => ({
          id: `merge-view-${m.id}`,
          label: `${memberTitle(m)} · ${m.ip || m.mac || `#${m.id}`}`,
          hint: mergeConfidenceLabel(m.merge_confidence) || undefined,
          onSelect: () => cb.onViewDevice(m.device as Device),
        })),
      })
    }
  }

  if (hasBlock) {
    items.push({
      id: 'merge-blocked-info',
      label: '已手动拆分，禁止自动合并该对',
      disabled: true,
      hint: group.blockedPairs.length ? `${group.blockedPairs.length} 对` : undefined,
    })
    const blocked = group.blockedPairs
    for (const b of blocked) {
      const otherId = group.lanIds.includes(b.primary_device_id) ? b.merged_device_id : b.primary_device_id
      const other = groups.flatMap((g) => g.allDevices).find((d) => d.id === otherId)
      items.push({
        id: `merge-auto-pair-${b.primary_device_id}-${b.merged_device_id}`,
        label: `恢复配对自动合并：${other ? deviceTitle(other) : `#${otherId}`}`,
        icon: RefreshCw,
        hint: other?.ip || undefined,
        disabled: !cb.onRestoreAutoPair,
        onSelect: () => cb.onRestoreAutoPair?.(b.primary_device_id, b.merged_device_id),
      })
    }
  }

  // Manual merge: current device joins another LAN group.
  items.push({
    id: 'merge-to-other',
    label: '合并到其他局域网设备…',
    icon: GitMerge,
    separatorBefore: hasMembers || hasBlock ? undefined : true,
    disabled: !cb.onLinkMerge || candidatesSorted.length === 0,
    hint: candidatesSorted.length === 0 ? '无可用局域网设备' : undefined,
    children: candidatesSorted.map((g) => ({
      id: `merge-to-other-${g.device.id}`,
      label: `${groupTitle(g)} · ${g.displayIp || '无 IP'}`,
      hint: g.isMergedGroup ? `已有 ${g.members.length} 个成员` : undefined,
      onSelect: () => cb.onLinkMerge?.(g.device, primary),
    })),
  })

  // Manual merge: another LAN group joins this device as primary.
  if (candidatesSorted.length > 0) {
    items.push({
      id: 'merge-from-other',
      label: '合并设备到当前设备…',
      icon: GitMerge,
      disabled: !cb.onLinkMerge,
      children: candidatesSorted.map((g) => ({
        id: `merge-from-other-${g.device.id}`,
        label: `${groupTitle(g)} · ${g.displayIp || '无 IP'}`,
        hint: g.isMergedGroup ? '将作为新成员' : undefined,
        onSelect: () => cb.onLinkMerge?.(primary, g.device),
      })),
    })
  }

  // Restore automatic merging (clears manual merges / split blocks).
  if (hasBlock || manualMerge || hasMembers) {
    items.push({
      id: 'merge-restore-auto',
      label: '恢复自动合并',
      icon: RefreshCw,
      separatorBefore: true,
      hint: hasBlock ? '已手动拆分' : manualMerge ? '已手动合并' : undefined,
      disabled: !cb.onRestoreAuto,
      onSelect: () => cb.onRestoreAuto?.(primary),
    })
  }

  return items
}

export interface MergePickerCallbacks {
  onPick: (primary: Device, secondary: Device) => void
}

/**
 * Flat LAN-group candidate list for a "merge to other device" picker dialog:
 * every non-gateway LAN group except `selfKey`, labelled with IP + members.
 */
export function mergeTargetGroups(selfKey: string, groups: DeviceGroup[]): DeviceGroup[] {
  return groups
    .filter(
      (g) =>
        !g.isTailnetOnly &&
        !isTailnet(g.device) &&
        g.key !== selfKey &&
        !g.device.is_gateway &&
        !groupIsSelf(g),
    )
    .sort((a, b) => a.displayIp.localeCompare(b.displayIp, undefined, { numeric: true }))
}
