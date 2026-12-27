import { api } from './api'
import { apiProblem } from './apiProblem'

import type { components } from './api.gen'
import { dataErrors } from '@/messages/dataErrors'

export type SiteSettings = components['schemas']['ReplaySiteSettings']
export type ReplayListItem = Omit<components['schemas']['ReplaySummary'], 'session_id'> & {
  session_id: string
}
export type ReplayList = Omit<components['schemas']['ReplayList'], 'data'> & { items: ReplayListItem[] }
export type ReplayListQuery = {
  from: string
  to: string
  q?: string
  min_duration?: number
  max_duration?: number
  has_events?: boolean
  saved?: boolean
  cursor?: string
  limit?: number
}
type GeneratedReplayStorageSettings = components['schemas']['ReplayStorageSettings']
export type ReplayStorageSettings = Omit<GeneratedReplayStorageSettings, 'backend'> & {
  backend: Omit<GeneratedReplayStorageSettings['backend'], 'value'> & { value: 'disk' | 's3' }
}

export class ReplayApiError extends Error {
  constructor(public readonly status: number, message: string, public readonly code?: string, public readonly available_from?: string) {
    super(message)
  }
}

function resultError(result: { error?: unknown; response: Response }): ReplayApiError {
  const problem = apiProblem(result.response, result.error)
  return new ReplayApiError(problem.status, problem.message, problem.code, problem.available_from)
}

function requireData<T>(result: { data?: T; error?: unknown; response: Response }): T {
  if (!result.response.ok) {
    throw resultError(result)
  }
  if (result.data === undefined) throw new ReplayApiError(result.response.status, dataErrors.replay.empty)
  return result.data
}

// Older servers encode an empty pattern list as null; the form needs an array.
export function normalizeReplaySettings(settings: SiteSettings): SiteSettings {
  return { ...settings, triggers: { ...settings.triggers, url_patterns: settings.triggers.url_patterns ?? [] } }
}

export async function getReplayInUse(orgId: number, signal?: AbortSignal): Promise<boolean> {
  return requireData(await api.GET('/api/private/orgs/{org}', { params: { path: { org: orgId } }, signal })).replay_in_use
}

export async function getReplaySettings(siteId: number, signal?: AbortSignal): Promise<SiteSettings> {
  return normalizeReplaySettings(requireData(await api.GET('/api/private/sites/{site_id}/replay-settings', {
    params: { path: { site_id: siteId } }, signal,
  })))
}

export async function putReplaySettings(siteId: number, settings: SiteSettings): Promise<SiteSettings> {
  return normalizeReplaySettings(requireData(await api.PUT('/api/private/sites/{site_id}/replay-settings', {
    params: { path: { site_id: siteId } },
    body: replaySettingsBody(settings),
  })))
}

// Submit the project opt-in and privacy constraints; the server rejects any
// attempted escalation beyond the instance policy. A value that a rule limits is
// left out, and the server keeps the one that the project has chosen itself.
export function replaySettingsBody(settings: SiteSettings) {
  const own = (setting: SiteSettings['sample_rate']) =>
    setting.restriction && setting.value === setting.maximum ? undefined : setting.value
  return {
    ...(settings.configured_enabled === undefined ? {} : { enabled: settings.configured_enabled }),
    mask: settings.mask.locked ? undefined : settings.mask.value,
    sample_rate: own(settings.sample_rate),
    retention_days: own(settings.retention_days),
    quota_bytes: own(settings.quota_bytes),
    triggers: settings.triggers,
    consent: settings.consent,
  }
}

export async function listReplays(
  siteId: number,
  query: ReplayListQuery,
  signal?: AbortSignal,
): Promise<ReplayList> {
  const data = requireData(await api.GET('/api/private/sites/{site_id}/replays', {
    params: { path: { site_id: siteId }, query }, signal,
  }))
  return { ...data, items: data.data.map((item) => ({ ...item, session_id: String(item.session_id) })) }
}

export async function setReplaySaved(siteId: number, sessionId: string, saved: boolean): Promise<void> {
  const params = { path: { site_id: siteId, session_id: sessionId } }
  const result = saved
    ? await api.PUT('/api/private/sites/{site_id}/replays/{session_id}/saved', { params })
    : await api.DELETE('/api/private/sites/{site_id}/replays/{session_id}/saved', { params })
  if (!result.response.ok) throw resultError(result)
}

export async function getReplayStorage(signal?: AbortSignal): Promise<ReplayStorageSettings> {
  return requireData(await api.GET('/api/private/instance/replay-storage', { signal })) as ReplayStorageSettings
}

export async function putReplayStorage(settings: ReplayStorageSettings, migrate: boolean): Promise<ReplayStorageSettings> {
  return requireData(await api.PUT('/api/private/instance/replay-storage', {
    body: {
      backend: settings.backend.value,
      dir: settings.dir.value,
      s3: {
        endpoint: settings.s3.value.endpoint,
        bucket: settings.s3.value.bucket,
        region: settings.s3.value.region,
        access_key: settings.s3.value.access_key,
        prefix: settings.s3.value.prefix,
      },
      migrate,
    },
  })) as ReplayStorageSettings
}

/** notCopied is the number of files that the person has seen; null means that it was not known. */
export async function stopOldReplayStorage(place: string, notCopied: number | null): Promise<ReplayStorageSettings> {
  return requireData(await api.DELETE('/api/private/instance/replay-storage/old', { params: { query: { place, not_copied: notCopied === null ? 'unknown' : String(notCopied) } } })) as ReplayStorageSettings
}

type Schemas = components['schemas']
export type LeftStorages = Schemas['ReplayLeftStorages']
export type LeftStorage = Schemas['ReplayLeftStorage']
export type EarlierStorage = Schemas['ReplayEarlierStorage']
export type LeftStorageInput = Schemas['ReplayLeftStorageInput']

/** The storages used before. Each change answers with the new list. */
export async function getLeftStorages(signal?: AbortSignal): Promise<LeftStorages> {
  return requireData(await api.GET('/api/private/instance/replay-storage/left', { signal }))
}

export async function addLeftStorage(body: LeftStorageInput): Promise<LeftStorages> {
  return requireData(await api.POST('/api/private/instance/replay-storage/left', { body }))
}

export async function confirmLeftStorage({ id, place }: LeftStorage): Promise<LeftStorages> {
  return requireData(await api.POST('/api/private/instance/replay-storage/left/{id}/confirm', { params: { path: { id } }, body: { place } }))
}

/** The kinds are those that the person has seen as missing. */
export async function confirmLeftStorageFilesGone({ id, place, vanished_kinds }: LeftStorage): Promise<LeftStorages> {
  return requireData(await api.POST('/api/private/instance/replay-storage/left/{id}/files-gone', { params: { path: { id } }, body: { place, kinds: vanished_kinds } }))
}

export async function setLeftStorageKeys({ id, place }: LeftStorage, keys: { access_key: string; secret_key: string }): Promise<LeftStorages> {
  return requireData(await api.PUT('/api/private/instance/replay-storage/left/{id}/keys', { params: { path: { id } }, body: { place, ...keys } }))
}

/** The number of waiting deletions is the one that the person has seen in `storage`. */
export async function removeLeftStorage({ id, place, pending_deletions }: LeftStorage): Promise<LeftStorages> {
  return requireData(await api.DELETE('/api/private/instance/replay-storage/left/{id}', { params: { path: { id } }, body: { place, pending_deletions } }))
}

export async function dismissEarlierStorage(place: string): Promise<LeftStorages> {
  return requireData(await api.DELETE('/api/private/instance/replay-storage/earlier', { body: { place } }))
}

export type ReplayData = { events: unknown[]; truncated: boolean }

export function parseReplayNDJSON(value: string): ReplayData {
  const lines = value.split('\n')
  let lastContent = lines.length - 1
  while (lastContent >= 0 && lines[lastContent].trim() === '') lastContent -= 1
  const events: unknown[] = []
  for (let index = 0; index <= lastContent; index += 1) {
    const line = lines[index].trim()
    if (!line) continue
    try {
      events.push(JSON.parse(line) as unknown)
    } catch {
      if (index === lastContent) return { events, truncated: true }
      throw new Error(dataErrors.replay.invalidEvent(index + 1))
    }
  }
  return { events, truncated: false }
}

export async function getReplayData(siteId: number, sessionId: string, signal?: AbortSignal): Promise<ReplayData> {
  const result = await api.GET('/api/private/sites/{site_id}/replays/{session_id}/data', {
    params: { path: { site_id: siteId, session_id: sessionId } }, signal, parseAs: 'text',
  })
  return parseReplayNDJSON(requireData(result))
}

/** Calls `arrived` for every piece, so that a slow download can be told from one that has stopped. */
export async function getReplayCSS(siteId: number, hash: string, signal: AbortSignal, arrived: () => void): Promise<string> {
  const body = requireData(await api.GET('/api/private/sites/{site_id}/replays/css/{hash}', {
    params: { path: { site_id: siteId, hash } }, signal, parseAs: 'stream',
  }))
  if (!body) return ''
  const reader = body.getReader()
  // The signal of a request can lose its hold on a long download, so the download is ended itself.
  signal.addEventListener('abort', () => { reader.cancel().catch(() => undefined) }, { once: true })
  const decoder = new TextDecoder()
  let text = ''
  for (;;) {
    const { done, value } = await reader.read()
    signal.throwIfAborted()
    if (done) return text + decoder.decode()
    arrived()
    text += decoder.decode(value, { stream: true })
  }
}
