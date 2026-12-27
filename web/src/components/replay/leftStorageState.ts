import type { LeftStorage } from '@/lib/replay-api'

/** These errors are not about the storage that has them: the storage in use or the start of the server is the reason. */
const ELSEWHERE: ReadonlySet<LeftStorage['error']> = new Set(['not_checked', 'used_storage_changed', 'used_storage_lost', 'used_storage_failed'] as const)

/** Files that were there are missing, and the server has not deleted them. */
export function filesVanished({ state, error, kept_reason, vanished_kinds }: LeftStorage): boolean {
  if (state === 'unconfirmed' || state === 'in_use') return false
  return vanished_kinds.length > 0 || error === 'files_vanished' || (state !== 'away' && kept_reason === 'files_vanished')
}

/** Deletions do not reach the storage or its files, and only an administrator can change that. */
export function needsAdministrator(storage: LeftStorage): boolean {
  const { state, error, pending_deletions } = storage
  if (state === 'in_use') return error !== null && pending_deletions > 0
  return state !== 'ok' || filesVanished(storage)
}

/**
 * Why a storage in which deletions work does not leave the list by itself. In the other states the
 * error says more: then the last count is older than it.
 */
export function keptReason(storage: LeftStorage): LeftStorage['kept_reason'] {
  if (filesVanished(storage)) return 'files_vanished'
  return storage.state === 'ok' || storage.state === 'refuses_deletions' ? storage.kept_reason : null
}

export type StorageLabel = LeftStorage['state'] | 'foreign' | 'files_missing' | 'not_checked'

/** What the badge says. Deletions are only said to work if the last count shows nothing against it. */
export function storageLabel(storage: LeftStorage): StorageLabel {
  const { state, error } = storage
  if (error === 'other_installation') return 'foreign'
  if (state === 'refuses_deletions') return state
  const kept = keptReason(storage)
  if (kept === 'files_vanished') return 'files_missing'
  return kept === 'not_readable' || kept === 'count_failed' || kept === 'count_unfinished' ? 'not_checked' : state
}

export type StorageAction = 'confirm' | 'keys' | 'filesGone' | 'giveUp'

/** What the page offers for a storage. */
export function storageActions(storage: LeftStorage): StorageAction[] {
  const { state, error, backend, secret_key_set, vanished_kinds } = storage
  if (ELSEWHERE.has(error)) return []
  const foreign = error === 'other_installation'
  const vanished = filesVanished(storage)
  const actions: StorageAction[] = []
  if (state === 'unconfirmed' && !foreign && (backend !== 's3' || secret_key_set)) actions.push('confirm')
  if (backend === 's3' && error !== 'bucket_missing' && !foreign && !vanished
    && (state === 'away' || state === 'refuses_deletions' || (state === 'unconfirmed' && !secret_key_set))) actions.push('keys')
  if (vanished && vanished_kinds.length > 0) actions.push('filesGone')
  if (state !== 'in_use' && (needsAdministrator(storage) || keptReason(storage))) actions.push('giveUp')
  return actions
}
