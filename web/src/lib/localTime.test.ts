import { describe, expect, it } from 'vitest'

import { incompleteTime, readLocalTime, toLocalInput } from './localTime'

const iso = (value: string, zone: string) => {
  const time = readLocalTime(value, zone)
  if ('error' in time || !time.iso) throw new Error(`${value} in ${zone}: ${JSON.stringify(time)}`)
  return time.iso
}

describe('readLocalTime', () => {
  it('reads the time in the zone, not in the one of the browser', () => {
    expect(readLocalTime('2026-11-15T08:30', 'Asia/Kathmandu')).toEqual({ iso: '2026-11-15T02:45:00.000Z', twice: false })
    expect(iso('2026-07-15T08:30', 'Europe/Berlin')).toBe('2026-07-15T06:30:00.000Z')
    expect(iso('2026-07-15T08:30', 'Mars/Olympus')).toBe('2026-07-15T08:30:00.000Z')
    expect(readLocalTime('', 'UTC')).toEqual({ iso: null })
  })

  it.each(['20266-05-06T10:00', '202666-05-06T10:00', '+020266-05-06T10:00', '2026-02', '2026-05-06', '2026-02-31T10:00', '2026-05-06T10:00Z', ' ', incompleteTime])(
    'has an error for %j, not the answer for an empty field', (value) => {
      expect(readLocalTime(value, 'UTC')).toEqual({ error: 'unreadable' })
    })

  it('does not go past the last year that the server can read', () => {
    expect(iso('9999-12-31T23:59', 'UTC')).toBe('9999-12-31T23:59:00.000Z')
    expect(readLocalTime('9999-12-31T23:59', 'America/New_York')).toEqual({ error: 'unreadable' })
  })

  it.each(['0001-01-01T00:00', '0002-05-06T10:00', '0020-05-06T10:00', '0099-12-31T23:59', '0202-05-06T10:00'])('finds no change of the clocks in %s, a year that is being typed', (value) => {
    expect(readLocalTime(value, 'UTC')).toEqual({ iso: `${value}:00.000Z`, twice: false })
    for (const zone of ['Europe/Berlin', 'America/New_York', 'Asia/Kathmandu', 'Pacific/Apia']) {
      expect(readLocalTime(value, zone), zone).toMatchObject({ iso: expect.any(String), twice: false })
    }
  })

  it.each([
    // zone, the last minute before, a skipped time, the first time after
    ['Europe/Berlin', '2030-03-31T01:59', '2030-03-31T02:30', '2030-03-31T03:00'],
    ['America/New_York', '2030-03-10T01:59', '2030-03-10T02:30', '2030-03-10T03:00'],
    ['Australia/Lord_Howe', '2030-10-06T01:59', '2030-10-06T02:15', '2030-10-06T02:30'],
    ['Pacific/Apia', '2011-12-29T23:59', '2011-12-30T12:00', '2011-12-31T00:00'],
  ])('knows the times that the clocks of %s skip', (zone, before, skipped, after) => {
    expect(readLocalTime(skipped, zone)).toEqual({ error: 'skipped' })
    expect(Date.parse(iso(after, zone)) - Date.parse(iso(before, zone))).toBe(60_000)
  })

  it('takes the first of two', () => {
    expect(readLocalTime('2030-10-27T02:30', 'Europe/Berlin')).toEqual({ iso: '2030-10-27T00:30:00.000Z', twice: true })
    expect(readLocalTime('2030-11-03T01:30', 'America/New_York')).toEqual({ iso: '2030-11-03T05:30:00.000Z', twice: true })
    expect(readLocalTime('2030-10-27T03:00', 'Europe/Berlin')).toMatchObject({ twice: false })
  })
})

describe('toLocalInput', () => {
  it('shows an instant on the clocks of the zone', () => {
    expect(toLocalInput('2030-05-06T19:08:42Z', 'Asia/Kolkata')).toBe('2030-05-07T00:38')
    expect(toLocalInput('2030-05-06T19:08:42Z', 'Mars/Olympus')).toBe('2030-05-06T19:08')
    expect(toLocalInput(null, 'UTC')).toBe('')
    expect(toLocalInput('garbage', 'UTC')).toBe('')
  })
})
