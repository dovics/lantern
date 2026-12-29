import { useInfiniteQuery, useQuery } from '@tanstack/react-query'
import {
  ApiError,
  fetchDeviceEvents,
  fetchDnsMetrics,
  fetchHealthSeries,
  fetchHealthSummary,
  fetchHealthTargets,
  fetchIpv6Metrics,
  fetchExposure,
  fetchSecurityEvents,
  fetchSecurityStatus,
  fetchServices,
  fetchSpeedMetrics,
  fetchWebhookDeliveries,
  fetchWebhookEvents,
  fetchWebhooks,
  fetchBoards,
  fetchDeviceIPs,
  fetchDeviceLinks,
  fetchDeviceMerges,
  fetchDevices,
  fetchHealth,
  fetchNotifications,
  fetchPortMappings,
  fetchScanStatus,
  fetchSettings,
  fetchSystem,
} from '../api/client'

export const queryKeys = {
  devices: ['devices'] as const,
  notifications: ['notifications'] as const,
  health: ['health'] as const,
  system: ['system'] as const,
  scan: ['scan-status'] as const,
  portMappings: ['port-mappings'] as const,
  deviceEvents: ['device-events'] as const,
  deviceEventsFor: (id: number) => ['device-events', id] as const,
  deviceIPs: ['device-ips'] as const,
  deviceIPsFor: (id: number) => ['device-ips', id] as const,
  settings: ['settings'] as const,
  // Phase 2
  services: ['services'] as const,
  healthTargets: ['health-targets'] as const,
  healthSummary: (range: string) => ['health-summary', range] as const,
  healthSeries: (targetKey: string, range: string) => ['health-series', targetKey, range] as const,
  dns: (range: string) => ['dns-metrics', range] as const,
  speed: (range: string) => ['speed-metrics', range] as const,
  ipv6: ['ipv6-metrics'] as const,
  // Phase 3
  securityStatus: ['security-status'] as const,
  securityEvents: (range: string) => ['security-events', range] as const,
  exposure: ['security-exposure'] as const,
  webhooks: ['webhooks'] as const,
  webhookEvents: ['webhook-events'] as const,
  webhookDeliveries: (id: number) => ['webhook-deliveries', id] as const,
  // Phase 4
  boards: ['topology-boards'] as const,
  // Phase 5 (optional: older backends return 404)
  deviceLinks: ['device-links'] as const,
  // Phase 6 (optional: older backends return 404)
  deviceMerges: ['device-merges'] as const,
}

/** True when a query failed because the backend could not be reached at all. */
export function isUnreachableError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 0
}

export function useDevicesQuery() {
  return useQuery({
    queryKey: queryKeys.devices,
    queryFn: fetchDevices,
    refetchInterval: 30_000,
    staleTime: 8_000,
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
    refetchInterval: 30_000,
    retry: 1,
  })
}

/** /api/system is the aggregate status endpoint (network, upnp, scan, caps). */
export function useSystemQuery() {
  return useQuery({
    queryKey: queryKeys.system,
    queryFn: fetchSystem,
    refetchInterval: 30_000,
    staleTime: 8_000,
    retry: 1,
  })
}

export function useScanStatusQuery() {
  return useQuery({
    queryKey: queryKeys.scan,
    queryFn: fetchScanStatus,
    refetchInterval: (query) => (query.state.data?.running ? 1_500 : 20_000),
    staleTime: 1_000,
    retry: 0,
  })
}

export function usePortMappingsQuery() {
  return useQuery({
    queryKey: queryKeys.portMappings,
    queryFn: fetchPortMappings,
    refetchInterval: 60_000,
    retry: 0,
  })
}

export function useSettingsQuery() {
  return useQuery({
    queryKey: queryKeys.settings,
    queryFn: fetchSettings,
    retry: 1,
  })
}

export function useDeviceEventsQuery(id: number | null) {
  return useInfiniteQuery({
    queryKey: queryKeys.deviceEventsFor(id ?? 0),
    queryFn: ({ pageParam }) =>
      fetchDeviceEvents(id as number, { limit: 30, before: pageParam || undefined }),
    initialPageParam: 0,
    getNextPageParam: (lastPage, allPages) => {
      if (!lastPage.next_before || lastPage.events.length === 0) return undefined
      const loaded = allPages.reduce((n, p) => n + p.events.length, 0)
      // Stop once every event the server knows about has been delivered.
      if (loaded >= lastPage.total) return undefined
      return lastPage.next_before
    },
    enabled: id != null,
    staleTime: 5_000,
    retry: 0,
  })
}

export function useDeviceIPsQuery(id: number | null) {
  return useQuery({
    queryKey: queryKeys.deviceIPsFor(id ?? 0),
    queryFn: () => fetchDeviceIPs(id as number),
    enabled: id != null,
    staleTime: 30_000,
    retry: 0,
  })
}

// --- Phase 2 query hooks ---

export function useServicesQuery() {
  return useQuery({
    queryKey: queryKeys.services,
    queryFn: () => fetchServices(),
    refetchInterval: 60_000,
    staleTime: 10_000,
    retry: 0,
  })
}

export function useHealthTargetsQuery() {
  return useQuery({
    queryKey: queryKeys.healthTargets,
    queryFn: fetchHealthTargets,
    refetchInterval: 60_000,
    staleTime: 10_000,
    retry: 0,
  })
}

export function useHealthSummaryQuery(range: string) {
  return useQuery({
    queryKey: queryKeys.healthSummary(range),
    queryFn: () => fetchHealthSummary(range),
    refetchInterval: 60_000,
    staleTime: 10_000,
    retry: 0,
  })
}

export function useHealthSeriesQuery(target: { deviceId?: number; targetIp?: string } | null, range: string) {
  const key = target ? (target.deviceId != null ? `d${target.deviceId}` : `ip${target.targetIp ?? ''}`) : 'none'
  return useQuery({
    queryKey: queryKeys.healthSeries(key, range),
    queryFn: () => fetchHealthSeries(target ?? {}, range),
    enabled: target != null,
    refetchInterval: 60_000,
    staleTime: 10_000,
    retry: 0,
  })
}

export function useDnsMetricsQuery(range: string) {
  return useQuery({
    queryKey: queryKeys.dns(range),
    queryFn: () => fetchDnsMetrics(range),
    refetchInterval: 60_000,
    staleTime: 10_000,
    retry: 0,
  })
}

export function useSpeedMetricsQuery(range: string) {
  return useQuery({
    queryKey: queryKeys.speed(range),
    queryFn: () => fetchSpeedMetrics(range),
    refetchInterval: (query) => (query.state.data?.running ? 2_500 : 60_000),
    staleTime: 5_000,
    retry: 0,
  })
}

export function useIpv6MetricsQuery() {
  return useQuery({
    queryKey: queryKeys.ipv6,
    queryFn: fetchIpv6Metrics,
    refetchInterval: 5 * 60_000,
    staleTime: 30_000,
    retry: 0,
  })
}

// --- Phase 3 query hooks ---

export function useSecurityStatusQuery() {
  return useQuery({
    queryKey: queryKeys.securityStatus,
    queryFn: fetchSecurityStatus,
    refetchInterval: 30_000,
    staleTime: 10_000,
    retry: 0,
  })
}

export function useSecurityEventsQuery(range: string) {
  return useQuery({
    queryKey: queryKeys.securityEvents(range),
    queryFn: () => fetchSecurityEvents({ range, limit: 100 }),
    refetchInterval: 60_000,
    staleTime: 10_000,
    retry: 0,
  })
}

export function useExposureQuery() {
  return useQuery({
    queryKey: queryKeys.exposure,
    queryFn: fetchExposure,
    // Cached snapshot on the backend; no polling — manual "重新检查" refreshes.
    staleTime: 60_000,
    retry: 0,
  })
}

export function useWebhooksQuery() {
  return useQuery({
    queryKey: queryKeys.webhooks,
    queryFn: fetchWebhooks,
    refetchInterval: 30_000,
    staleTime: 10_000,
    retry: 0,
  })
}

export function useWebhookEventsQuery() {
  return useQuery({
    queryKey: queryKeys.webhookEvents,
    queryFn: fetchWebhookEvents,
    staleTime: 5 * 60_000,
    retry: 0,
  })
}

export function useWebhookDeliveriesQuery(id: number | null) {
  return useQuery({
    queryKey: queryKeys.webhookDeliveries(id ?? 0),
    queryFn: () => fetchWebhookDeliveries(id as number, 10),
    enabled: id != null,
    staleTime: 5_000,
    retry: 0,
  })
}

export function useBoardsQuery() {
  return useQuery({
    queryKey: queryKeys.boards,
    queryFn: fetchBoards,
    staleTime: 30_000,
    refetchOnWindowFocus: false,
    retry: 0,
  })
}

/**
 * Device links (optional Phase 5 backend). On an older backend this answers
 * 404 — `retry: 0` avoids noisy retries and `isError` callers degrade to the
 * plain (unmerged) UI without showing an error.
 */
export function useDeviceLinksQuery() {
  return useQuery({
    queryKey: queryKeys.deviceLinks,
    queryFn: fetchDeviceLinks,
    refetchInterval: 60_000,
    staleTime: 15_000,
    refetchOnWindowFocus: false,
    retry: 0,
  })
}

/**
 * Duplicate LAN device merges (optional Phase 6 backend). On an older backend
 * this answers 404 — `retry: 0` keeps it quiet and callers hide merge UI.
 */
export function useDeviceMergesQuery() {
  return useQuery({
    queryKey: queryKeys.deviceMerges,
    queryFn: fetchDeviceMerges,
    refetchInterval: 60_000,
    staleTime: 15_000,
    refetchOnWindowFocus: false,
    retry: 0,
  })
}
