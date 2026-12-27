import { useCallback, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { Device } from '../api/types'
import { ApiError, errorMessage, updateDeviceLink, type DeviceLinkUpdateInput } from '../api/client'
import { queryKeys } from './queries'
import { useToast } from '../components/Toast'
import { deviceTitle } from '../lib/deviceMeta'
import { isP3NotReady } from '../lib/p3Error'

/** Chinese error text for a failed link API call. */
export function deviceLinkErrorText(err: unknown, fallback = '操作失败'): string {
  if (err instanceof ApiError) {
    const bodyMsg = errorMessage(err.body, '')
    if (isP3NotReady(err)) return '设备关联接口尚未提供（后端未就绪）'
    if (err.status === 503) return `设备关联服务未启用${bodyMsg ? `：${bodyMsg}` : ''}`
    if (err.status === 0) return '无法连接后端服务'
    if (bodyMsg) return bodyMsg
    if (err.message) return err.message
  }
  if (err instanceof Error && err.message) return err.message
  return fallback
}

/**
 * LAN ↔ Tailscale link mutations (unlink / manual link / restore auto).
 * Each action POSTs /api/device-links, refreshes devices + device-links and
 * reports the result with a toast. Failures (e.g. 404 on an older backend)
 * surface a Chinese error toast via `errorMessage`.
 */
export function useDeviceLinkActions() {
  const queryClient = useQueryClient()
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  const inFlight = useRef(false)

  const refresh = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: queryKeys.devices })
    void queryClient.invalidateQueries({ queryKey: queryKeys.deviceLinks })
  }, [queryClient])

  const run = useCallback(
    async (input: DeviceLinkUpdateInput, okText: string): Promise<boolean> => {
      if (inFlight.current) return false
      inFlight.current = true
      setBusy(true)
      try {
        await updateDeviceLink(input)
        refresh()
        toast.push(okText, 'success')
        return true
      } catch (err) {
        toast.push(`设备关联操作失败：${deviceLinkErrorText(err)}`, 'warn')
        return false
      } finally {
        inFlight.current = false
        setBusy(false)
      }
    },
    [refresh, toast],
  )

  const unlink = useCallback(
    (lan: Device, tailnet: Device) => {
      return run(
        { lan_device_id: lan.id, tailnet_device_id: tailnet.id, action: 'unlink' },
        `已解除 ${deviceTitle(lan)} 与 Tailscale 节点 ${deviceTitle(tailnet)} 的关联（不再自动关联）`,
      )
    },
    [run],
  )

  const link = useCallback(
    (lan: Device, tailnet: Device) =>
      run(
        { lan_device_id: lan.id, tailnet_device_id: tailnet.id, action: 'link' },
        `已关联 ${deviceTitle(lan)} ↔ Tailscale 节点 ${deviceTitle(tailnet)}`,
      ),
    [run],
  )

  const restoreAuto = useCallback(
    (tailnet: Device) => {
      // Single-id `auto`: clears every manual override (manual links + blocks)
      // involving this tailnet device, then recomputes links immediately.
      return run(
        { tailnet_device_id: tailnet.id, action: 'auto' },
        `已恢复自动关联：Tailscale 节点 ${deviceTitle(tailnet)}`,
      )
    },
    [run],
  )

  return { busy, unlink, link, restoreAuto }
}
