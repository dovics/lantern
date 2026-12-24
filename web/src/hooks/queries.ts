import { useQuery } from '@tanstack/react-query'
import {
  fetchDeviceEvents,
  fetchDevices,
  fetchHealth,
  fetchNotifications,
  fetchPortMappings,
} from '../api/client'

export const queryKeys = {
  devices: ['devices'] as const,
  notifications: ['notifications'] as const,
  health: ['health'] as const,
  portMappings: ['port-mappings'] as const,
  deviceEvents: ['device-events'] as const,
  deviceEventsFor: (id: number) => ['device-events', id] as const,
}

export function useDevicesQuery() {
  return useQuery({
    queryKey: queryKeys.devices,
    queryFn: fetchDevices,
    refetchInterval: 30_000,
    staleTime: 10_000,
    retry: 1,
  })
}

export function useNotificationsQuery() {
  return useQuery({
    queryKey: queryKeys.notifications,
    queryFn: fetchNotifications,
    refetchInterval: 60_000,
    staleTime: 15_000,
    retry: 1,
  })
}

export function useHealthQuery() {
  return useQuery({
    queryKey: queryKeys.health,
    queryFn: fetchHealth,
    refetchInterval: 60_000,
    retry: 1,
  })
}

export function usePortMappingsQuery() {
  return useQuery({
    queryKey: queryKeys.portMappings,
    queryFn: fetchPortMappings,
    refetchInterval: 60_000,
    retry: 1,
  })
}

export function useDeviceEventsQuery(id: number | null) {
  return useQuery({
    queryKey: queryKeys.deviceEventsFor(id ?? 0),
    queryFn: () => fetchDeviceEvents(id as number),
    enabled: id != null,
    staleTime: 5_000,
    retry: 0,
  })
}
