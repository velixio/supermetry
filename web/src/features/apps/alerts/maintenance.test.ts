import { describe, expect, it } from 'vitest'

import { formatInZone, localInstant, nextOccurrences, zonedInstant } from './maintenance'

describe('localInstant', () => {
  it('reads the value of a date field as time in the given zone', () => {
    expect(localInstant('2026-11-15T08:30', 'Asia/Kathmandu')).toBe('2026-11-15T02:45:00.000Z')
    expect(localInstant('2026-07-15T08:30', 'Europe/Berlin')).toBe('2026-07-15T06:30:00.000Z')
    expect(localInstant('', 'UTC')).toBeUndefined()
  })
})

describe('formatInZone', () => {
  it('shows the time in the zone, or in UTC and says so when the browser does not know the zone', () => {
    const at = new Date('2026-11-15T02:45:00Z')
    expect(formatInZone(at, 'Asia/Kathmandu')).toBe('Sun, 15 Nov 2026, 08:30')
    expect(formatInZone(at, 'Mars/Olympus')).toBe('Sun, 15 Nov 2026, 02:45 UTC')
  })
})

describe('nextOccurrences', () => {
  it('finds the next two Sunday 02:00 windows in Berlin (winter time)', () => {
    const out = nextOccurrences([0], '02:00', 120, 'Europe/Berlin', new Date('2026-11-18T12:00:00Z'))
    expect(out.map((o) => o.start.toISOString())).toEqual(['2026-11-22T01:00:00.000Z', '2026-11-29T01:00:00.000Z'])
    expect(out[0].end.toISOString()).toBe('2026-11-22T03:00:00.000Z')
  })

  it('follows the DST switch: 02:00 Berlin on 2027-03-28 is 01:00Z, a week later 00:00Z', () => {
    const out = nextOccurrences([0], '02:00', 120, 'Europe/Berlin', new Date('2027-03-22T00:00:00Z'))
    expect(out[0].start.toISOString()).toBe('2027-03-28T01:00:00.000Z')
    expect(out[1].start.toISOString()).toBe('2027-04-04T00:00:00.000Z')
  })

  it('handles a half-hour zone and skips a window that already started', () => {
    expect(zonedInstant(2026, 11, 22, 9, 0, 'Asia/Kolkata')).toBe(Date.parse('2026-11-22T03:30:00Z'))
    const out = nextOccurrences([0], '02:00', 60, 'UTC', new Date('2026-11-22T02:30:00Z'))
    expect(out[0].start.toISOString()).toBe('2026-11-29T02:00:00.000Z')
  })

  it('returns nothing without days or with a bad time', () => {
    expect(nextOccurrences([], '02:00', 60, 'UTC', new Date())).toEqual([])
    expect(nextOccurrences([1], 'xx', 60, 'UTC', new Date())).toEqual([])
  })
})
