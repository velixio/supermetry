import { knownZone } from '@/lib/format'

const day = 86_400_000

/** The zone of the browser, for pages that belong to no project. */
export const browserZone = () => new Intl.DateTimeFormat().resolvedOptions().timeZone

/** The offset (ms) of a zone from UTC at an instant. */
export function zoneOffset(at: number, timeZone: string): number {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone, hourCycle: 'h23', era: 'short', year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric', second: 'numeric',
  }).formatToParts(new Date(at))
  const text = (type: string) => parts.find((p) => p.type === type)?.value
  const get = (type: string) => Number(text(type))
  const clock = new Date(0)
  // Not Date.UTC, which takes the years 0 to 99 for 1900 to 1999.
  clock.setUTCFullYear(text('era') === 'BC' ? 1 - get('year') : get('year'), get('month') - 1, get('day'))
  clock.setUTCHours(get('hour'), get('minute'), get('second'))
  return clock.getTime() - Math.floor(at / 1000) * 1000
}

const compared = new Map<string, boolean>()

/**
 * Whether the clocks of two zones agree, on every day from 2015 until two years from now. The names do not tell: zones
 * were renamed, and browsers differ in which name they use, for example Asia/Calcutta or Asia/Kolkata.
 */
export function sameClocks(one: string, other: string): boolean {
  const zones = [knownZone(one), knownZone(other)]
  if (zones[0] === zones[1]) return true
  const key = zones.join()
  let same = compared.get(key)
  if (same === undefined) {
    const [a, b] = zones.map((timeZone) => new Intl.DateTimeFormat('en-US', { timeZone, hourCycle: 'h23', day: 'numeric', hour: 'numeric', minute: 'numeric' }))
    same = true
    const end = Date.now() + 730 * day
    for (let at = Date.UTC(2015, 0, 1, 12); same && at < end; at += day) same = a!.format(at) === b!.format(at)
    compared.set(key, same)
  }
  return same
}

/** An instant as the value of a datetime-local input: the time on the clocks of a zone, to the minute. */
export function toLocalInput(iso: string | null, timeZone: string): string {
  const at = iso ? Date.parse(iso) : NaN
  return Number.isNaN(at) ? '' : new Date(at + zoneOffset(at, knownZone(timeZone))).toISOString().slice(0, 16)
}

/** The value of a field that is partly filled in; the browser itself reports it like an empty one. */
export const incompleteTime = 'incomplete'

/**
 * What the value of a datetime-local input says. `iso` exists only without an error, so a caller has to look for the
 * error first and cannot take a value that it cannot send for an empty field.
 */
export type LocalTime =
  /** The instant; the first one if the clocks show the time twice, as on the day that summer time ends. */
  | { iso: string; twice: boolean }
  /** The field is empty. */
  | { iso: null }
  /** `skipped`: the clocks skip the time, as on the day that summer time starts. `unreadable`: anything else but a date and a time. */
  | { error: 'skipped' | 'unreadable' }

/** Reads the value of a datetime-local input ("2026-11-15T08:30") as the time on the clocks of a zone. */
export function readLocalTime(value: string, timeZone: string): LocalTime {
  if (value === '') return { iso: null }
  const minute = value.slice(0, 16)
  const wall = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?$/.test(value) ? Date.parse(`${minute}Z`) : NaN
  if (Number.isNaN(wall) || new Date(wall).toISOString().slice(0, 16) !== minute) return { error: 'unreadable' }
  const zone = knownZone(timeZone)
  // The offsets before and after a change of the clocks near this time; an instant counts only if the clocks then show it.
  const offsets = new Set([zoneOffset(wall - day, zone), zoneOffset(wall + day, zone)])
  const instants = [...offsets].map((offset) => wall - offset).filter((at) => at + zoneOffset(at, zone) === wall).sort((a, b) => a - b)
  if (!instants.length) return { error: 'skipped' }
  const iso = new Date(instants[0]!).toISOString()
  // The last hours of the year 9999 can be in the year 10000 in UTC, which the server cannot read.
  return iso.length === 24 ? { iso, twice: instants.length > 1 } : { error: 'unreadable' }
}
