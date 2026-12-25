import type { ReplayStorageSettings } from '@/lib/replay-api'
import { pagesSiteReplay } from '@/messages/pagesSiteReplay'

export function oldStoragePlace(storage: NonNullable<ReplayStorageSettings['old_storage']>): string {
  return storage.backend === 'unknown' ? pagesSiteReplay.storage.oldUnknownPlace : storage.place
}
