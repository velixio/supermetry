import { knownZone } from '@/lib/format'
import { formatDateTime } from '@/lib/i18n/intl'

/** Tolerant view of the scrubbed Sentry-shaped body: every field may be missing. */
export type BodyFrame = { filename?: string; function?: string; module?: string; lineno?: number; colno?: number; in_app?: boolean; trust?: string; context_line?: string; pre_context?: string[]; post_context?: string[] }
export type BodyException = { type?: string; value?: string; mechanism?: { type?: string; handled?: boolean }; thread?: { id?: string; name?: string; crashed?: boolean }; frames?: BodyFrame[] }
export type BodyBreadcrumb = { timestamp?: string | number; type?: string; category?: string; level?: string; message?: string; data?: Record<string, unknown> }
export type BodyAttachment = { name?: string; type?: string; content_type?: string; size?: number; stored?: boolean }
export type BodyMissingDebug = { kind?: string; debug_id?: string; code_file?: string; arch?: string }
export type EventBodyView = {
  release?: string
  symbolication?: string
  unfinished?: boolean
  missing_debug?: BodyMissingDebug[]
  message?: string
  exceptions?: BodyException[]
  breadcrumbs?: BodyBreadcrumb[]
  contexts?: Record<string, Record<string, unknown> | undefined>
  request?: { method?: string; url?: string; headers?: Record<string, string> }
  tags?: Record<string, unknown>
  attachments?: BodyAttachment[]
  sdk?: { name?: string; version?: string }
}

const asArray = <T,>(value: unknown): T[] => (Array.isArray(value) ? (value as T[]) : [])
const asRecord = (value: unknown): Record<string, unknown> => (value && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : {})

/** Normalise an unknown body into arrays and records so the view never branches on undefined. */
export function readBody(raw: unknown) {
  const body = asRecord(raw) as EventBodyView
  return {
    release: typeof body.release === 'string' ? body.release : '',
    symbolication: typeof body.symbolication === 'string' ? body.symbolication : '',
    unfinished: body.unfinished === true,
    missingDebug: asArray<BodyMissingDebug>(body.missing_debug).filter((m) => typeof m?.debug_id === 'string' && m.debug_id !== ''),
    message: typeof body.message === 'string' ? body.message : '',
    exceptions: asArray<BodyException>(body.exceptions).map((exception) => ({ ...exception, frames: asArray<BodyFrame>(exception?.frames) })),
    breadcrumbs: asArray<BodyBreadcrumb>(body.breadcrumbs),
    contexts: Object.entries(asRecord(body.contexts)).filter(([, value]) => value && typeof value === 'object') as [string, Record<string, unknown>][],
    request: body.request && typeof body.request === 'object' ? body.request : undefined,
    tags: Object.entries(asRecord(body.tags)),
    attachments: asArray<BodyAttachment>(body.attachments),
    sdk: body.sdk && typeof body.sdk === 'object' ? body.sdk : undefined,
  }
}

export function frameLabel(frame: BodyFrame): string {
  const where = frame.filename || frame.module || '<unknown>'
  const position = frame.lineno ? `:${frame.lineno}${frame.colno ? `:${frame.colno}` : ''}` : ''
  return `${where}${position}`
}

/** The server cuts a source line at 200 bytes of UTF-8, or up to 3 before, between two characters. So a line this long is minified code or too long to read. */
const CUT_LINE = 197
const bytes = new TextEncoder()

/** The SDKs mark a line they cut with "{snip}", which bundled code has nearly always. */
const isReadableLine = (line: unknown) => typeof line === 'string' && line.trim() !== '' && bytes.encode(line).length < CUT_LINE && !line.includes('{snip}')

/** True when the app's own frames, or all frames if none is marked so, already show readable source: source maps would add nothing. */
export function hasReadableSource(exceptions: BodyException[]): boolean {
  const frames = exceptions.flatMap((exception) => exception.frames ?? [])
  const own = frames.filter((frame) => frame.in_app === true)
  const relevant = own.length > 0 ? own : frames
  return relevant.length > 0 && relevant.every((frame) => isReadableLine(frame.context_line))
}

/** Clock time in the project's time zone, like the event's own time. */
export function crumbTime(value: string | number | undefined, timeZone: string): string {
  if (value === undefined || value === '') return ''
  const date = new Date(typeof value === 'number' ? value * 1000 : value)
  if (Number.isNaN(date.getTime())) return String(value)
  return formatDateTime(date, { timeZone: knownZone(timeZone), timeStyle: 'medium', hourCycle: 'h23' })
}

export function show(value: unknown): string {
  if (typeof value === 'string') return value
  if (value === null || value === undefined) return ''
  return typeof value === 'object' ? JSON.stringify(value) : String(value)
}
