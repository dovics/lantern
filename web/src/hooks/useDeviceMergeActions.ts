import { useCallback, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { Device } from '../api/types'
import { ApiError, errorMessage, updateDeviceMerge, type DeviceMergeUpdateInput } from '../api/client'
import { queryKeys } from './queries'
import { useToast } from '../components/Toast'
import { deviceTitle } from '../lib/deviceMeta'
import { isP3NotReady } from '../lib/p3Error'

/** Chinese error text for a failed merge API call. */
export function deviceMergeErrorText(err: unknown, fallback = '操作失败'): string {
  if (err instanceof ApiError) {
    const bodyMsg = errorMessage(err.body, '')
    if (isP3NotReady(err)) return '设备合并接口尚未提供（后端未就绪）'
    if (err.status === 503) return `设备合并服务未启用${bodyMsg ? `：${bodyMsg}` : ''}`
    if (err.status === 0) return '无法连接后端服务'
    if (bodyMsg) return bodyMsg
    if (err.message) return err.message
  }
  if (err instanceof Error && err.message) return err.message
  return fallback
}

/**
 * Duplicate LAN device merge mutations (manual merge / split / restore auto).
 * Each action POSTs /api/device-merges, refreshes devices + merges + links and
 * reports the result with a toast. Failures surface a Chinese error toast.
 */
export function useDeviceMergeActions() {
  const queryClient = useQueryClient()
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  const inFlight = useRef(false)

  const refresh = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
    void queryClient.invalidateQueries({ queryKey: queryKeys.deviceMerges })
    void queryClient.invalidateQueries({ queryKey: queryKeys.deviceLinks })
  }, [queryClient])

  const run = useCallback(
    async (input: DeviceMergeUpdateInput, okText: string): Promise<boolean> => {
      if (inFlight.current) return false
      inFlight.current = true
      setBusy(true)
      try {
        await updateDeviceMerge(input)
        refresh()
        toast.push(okText, 'success')
        return true
      } catch (err) {
        toast.push(`设备合并操作失败：${deviceMergeErrorText(err)}`, 'warn')
        return false
      } finally {
        inFlight.current = false
        setBusy(false)
      }
    },
    [refresh, toast],
  )

  /** Manually merge `secondary` into `primary` (replaces conflicting merges). */
  const link = useCallback(
    (primary: Device, secondary: Device) =>
      run(
        { primary_device_id: primary.id, merged_device_id: secondary.id, action: 'link' },
        `已将 ${deviceTitle(secondary)} 合并到 ${deviceTitle(primary)}`,
      ),
    [run],
  )

  /** Split `secondary` out of `primary` and block automatic re-merging of the pair. */
  const unlink = useCallback(
    (primary: Device, secondary: Device) =>
      run(
        { primary_device_id: primary.id, merged_device_id: secondary.id, action: 'unlink' },
        `已拆分 ${deviceTitle(secondary)}（不再自动合并到 ${deviceTitle(primary)}）`,
      ),
    [run],
  )

  /** Clear manual merge overrides involving `device` and recompute merges. */
  const restoreAuto = useCallback(
    (device: Device) => {
      // Single-id `auto`: clears every manual override (manual merges + split
      // blocks) involving this device, then recomputes merges immediately.
      return run(
        { primary_device_id: device.id, action: 'auto' },
        `已恢复自动合并：${deviceTitle(device)}`,
      )
    },
    [run],
  )

  /** Clear the manual split block for one exact (primary, merged) pair. */
  const restoreAutoPair = useCallback(
    (primaryId: number, mergedId: number) =>
      run(
        { primary_device_id: primaryId, merged_device_id: mergedId, action: 'auto' },
        '已恢复该设备的自动合并',
      ),
    [run],
  )

  return { busy, link, unlink, restoreAuto, restoreAutoPair }
}
