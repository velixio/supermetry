import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'

import { isReauthRequired } from '@/lib/reauth'
import {
  getLeftStorages,
  getReplayData,
  getReplayInUse,
  getReplaySettings,
  getReplayStorage,
  putReplaySettings,
  putReplayStorage,
  stopOldReplayStorage,
  ReplayApiError,
  type LeftStorages,
  type ReplayStorageSettings,
  type SiteSettings,
} from '@/lib/replay-api'
import { pagesLeftStorage } from '@/messages/pagesLeftStorage'

export const replayKeys = {
  settings: (siteId: number) => ['replay', siteId, 'settings'] as const,
  data: (siteId: number, sessionId: string) => ['replay', siteId, 'data', sessionId] as const,
  storage: ['replay', 'storage'] as const,
  leftStorages: ['replay', 'left-storages'] as const,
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

/**
 * Whether the menu leads to the storage of recordings: a project of the organization has replay on or still has
 * recordings, or the server knows storages used before. It tells those only to who may change them.
 */
export function useReplayStorageShown(orgId?: number): boolean {
  const inUse = useQuery({ queryKey: replayKeys.inUse(orgId ?? 0), queryFn: ({ signal }) => getReplayInUse(orgId!, signal), enabled: Boolean(orgId) })
  const left = useLeftStorages(!inUse.isPending && !inUse.data).data
  return inUse.data || Boolean(left && left.storages.length + left.earlier.length > 0)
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
    onSuccess: (settings) => {
      client.setQueryData(replayKeys.storage, settings)
      // The storage before can be on the list now.
      void client.invalidateQueries({ queryKey: replayKeys.leftStorages })
    },
  })
}

export function useStopOldReplayStorage(confirm: Confirm) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ place, notCopied }: { place: string; notCopied: number | null }) => confirm(() => stopOldReplayStorage(place, notCopied)),
    onSuccess: (settings) => {
      client.setQueryData(replayKeys.storage, settings)
      // The storage before can be on the list now.
      void client.invalidateQueries({ queryKey: replayKeys.leftStorages })
    },
  })
}

/** The server asks each storage before it answers, so this can take some seconds. */
export function useLeftStorages(enabled = true) {
  return useQuery({ queryKey: replayKeys.leftStorages, queryFn: ({ signal }) => getLeftStorages(signal), enabled, retry: false })
}

/** Whether the server can have done what was asked although nobody was told. */
export function isAnswerLost(error: unknown): boolean {
  return !isReauthRequired(error) && !(error instanceof ReplayApiError && (error.status < 500 || error.code))
}

/**
 * Runs one change of the list. After a refusal the list is loaded again, because it was not what the person saw,
 * and after a lost answer, because the change can be made. `still` tells whether the new list has the dialog that
 * asked; if not, nothing in the page can show the reason, so a toast does. `tellsLost`: the caller itself says what
 * the new list means after a lost answer.
 */
export function useChangeLeftStorages(confirm: Confirm) {
  const client = useQueryClient()
  return async (change: () => Promise<LeftStorages>, still?: (list: LeftStorages) => boolean, tellsLost = false): Promise<void> => {
    try {
      const list = await confirm(change)
      await client.cancelQueries({ queryKey: replayKeys.leftStorages })
      client.setQueryData(replayKeys.leftStorages, list)
    } catch (error) {
      const lost = isAnswerLost(error)
      if (lost || (error instanceof ReplayApiError && (error.status === 409 || error.status >= 500))) {
        await client.refetchQueries({ queryKey: replayKeys.leftStorages })
        const list = client.getQueryData<LeftStorages>(replayKeys.leftStorages)
        if (still && list && !still(list)) {
          if (!lost && error instanceof Error) toast.error(error.message)
          else if (!tellsLost) toast.info(pagesLeftStorage.answerLost)
        }
      }
      throw error
    }
  }
}
