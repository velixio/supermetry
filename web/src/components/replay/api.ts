import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import {
  getReplayData,
  getReplayInUse,
  getReplaySettings,
  getReplayStorage,
  putReplaySettings,
  putReplayStorage,
  stopOldReplayStorage,
  ReplayApiError,
  type ReplayStorageSettings,
  type SiteSettings,
} from '@/lib/replay-api'

export const replayKeys = {
  settings: (siteId: number) => ['replay', siteId, 'settings'] as const,
  data: (siteId: number, sessionId: string) => ['replay', siteId, 'data', sessionId] as const,
  storage: ['replay', 'storage'] as const,
  inUse: (orgId: number) => ['replay', 'in-use', orgId] as const,
}

export function useReplayAvailability(siteId?: number) {
  const query = useQuery({
    queryKey: replayKeys.settings(siteId ?? 0),
    queryFn: ({ signal }) => getReplaySettings(siteId!, signal),
    enabled: Boolean(siteId),
    retry: (count, error) => !(error instanceof ReplayApiError && error.status === 404) && count < 1,
  })
  // On only when SUPERMETRY_REPLAY_ENABLED is set; the settings tab still loads to show "Off".
  return { ...query, enabled: query.isSuccess && query.data.enabled }
}

/** Whether a project of the organization has replay on or still has recordings. */
export function useReplayInUse(orgId?: number): boolean {
  return useQuery({ queryKey: replayKeys.inUse(orgId ?? 0), queryFn: ({ signal }) => getReplayInUse(orgId!, signal), enabled: Boolean(orgId) }).data ?? false
}

export function useReplaySettings(siteId: number) {
  return useQuery({ queryKey: replayKeys.settings(siteId), queryFn: ({ signal }) => getReplaySettings(siteId, signal) })
}

export function useSaveReplaySettings(siteId: number) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (settings: SiteSettings) => putReplaySettings(siteId, settings),
    onSuccess: (settings) => client.setQueryData(replayKeys.settings(siteId), settings),
  })
}

export function useReplayData(siteId: number, sessionId: string) {
  return useQuery({
    queryKey: replayKeys.data(siteId, sessionId),
    queryFn: ({ signal }) => getReplayData(siteId, sessionId, signal),
  })
}

export function useReplayStorage() {
  return useQuery({ queryKey: replayKeys.storage, queryFn: ({ signal }) => getReplayStorage(signal) })
}

/** `withReauth` of useReauth: these requests need a recent confirmation of the account. */
type Confirm = <T>(run: () => Promise<T>) => Promise<T>

export function useSaveReplayStorage(confirm: Confirm) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ settings, migrate }: { settings: ReplayStorageSettings; migrate: boolean }) => confirm(() => putReplayStorage(settings, migrate)),
    onSuccess: (settings) => client.setQueryData(replayKeys.storage, settings),
  })
}

export function useStopOldReplayStorage(confirm: Confirm) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ place, notCopied }: { place: string; notCopied: number | null }) => confirm(() => stopOldReplayStorage(place, notCopied)),
    onSuccess: (settings) => client.setQueryData(replayKeys.storage, settings),
  })
}
