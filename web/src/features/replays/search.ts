import {
  firstPage,
  parseDashboardSearch,
  parsePaginationSearch,
  positiveSearchID,
  searchRecord,
  type DashboardSearch,
  type PaginationSearch,
} from '@/lib/search'

export type ReplayLayout = 'table' | 'cards'

export type ReplaySearch = DashboardSearch & PaginationSearch & {
  replay?: string
  q?: string
  min_duration?: number
  max_duration?: number
  has_events?: boolean
  saved?: boolean
  layout?: ReplayLayout
}

function optionalBoundedInteger(value: unknown): number | undefined {
  const parsed = typeof value === 'number' ? value : typeof value === 'string' && value !== '' ? Number(value) : Number.NaN
  return Number.isInteger(parsed) && parsed >= 0 && parsed <= 31_536_000 ? parsed : undefined
}

function optionalBoolean(value: unknown): boolean | undefined {
  if (value === true || value === 'true') return true
  if (value === false || value === 'false') return false
  return undefined
}

export function parseReplaySearch(value: unknown): ReplaySearch {
  const raw = searchRecord(value)
  const replay = positiveSearchID(raw.replay)
  // The router reads ?q=true and ?q=false as booleans; here they are words.
  const query = typeof raw.q === 'string' || typeof raw.q === 'boolean' ? String(raw.q).trim() : ''
  const minDuration = optionalBoundedInteger(raw.min_duration)
  const maxDuration = optionalBoundedInteger(raw.max_duration)
  const hasEvents = optionalBoolean(raw.has_events)
  const saved = optionalBoolean(raw.saved)
  return {
    ...parseDashboardSearch(raw),
    ...parsePaginationSearch(raw),
    ...(replay ? { replay } : {}),
    q: query && [...query].length <= 200 ? query : undefined,
    min_duration: minDuration,
    max_duration: maxDuration,
    has_events: hasEvents,
    saved,
    layout: raw.layout === 'cards' || raw.layout === 'table' ? raw.layout : undefined,
  }
}

export function replayFilterSearch(search: ReplaySearch | Record<string, unknown>, patch: Partial<ReplaySearch>): ReplaySearch & { page: number; cursors: string[] } {
  return firstPage({ ...parseReplaySearch(search), ...patch })
}

function replayLayoutKey(userId: number): string {
  return `supermetry:replays:layout:v1:${userId}`
}

export function readReplayLayout(userId: number): ReplayLayout {
  if (typeof window === 'undefined') return 'table'
  try {
    return window.localStorage.getItem(replayLayoutKey(userId)) === 'cards' ? 'cards' : 'table'
  } catch {
    return 'table'
  }
}

export function rememberReplayLayout(userId: number, layout: ReplayLayout): void {
  if (typeof window === 'undefined') return
  try {
    window.localStorage.setItem(replayLayoutKey(userId), layout)
  } catch {
    // Browser privacy settings may disable storage; the URL value still works.
  }
}
