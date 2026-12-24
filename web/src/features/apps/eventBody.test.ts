import { describe, expect, it } from 'vitest'

import { crumbTime, hasReadableSource } from './eventBody'

const line = (context_line: string) => [{ frames: [{ in_app: true, context_line }] }]

describe('hasReadableSource', () => {
  it('counts the bytes of a line, as the server does when it cuts one', () => {
    expect(hasReadableSource(line('const total = cart.total'))).toBe(true)
    expect(hasReadableSource(line('x'.repeat(200)))).toBe(false)
    // 66 characters of 3 bytes are 198 bytes: the next one did not fit.
    expect(hasReadableSource(line('购'.repeat(66)))).toBe(false)
    expect(hasReadableSource(line('购'.repeat(60)))).toBe(true)
  })
})

describe('crumbTime', () => {
  it('shows the time in the zone of the project', () => {
    expect(crumbTime(1_794_632_400, 'Asia/Kathmandu')).toBe('10:45:00')
    expect(crumbTime('2026-11-14T05:00:02Z', 'UTC')).toBe('05:00:02')
  })

  it('shows UTC for a zone that the browser does not know, and an unreadable time as it is', () => {
    expect(crumbTime('2026-11-14T05:00:02Z', 'Mars/Olympus')).toBe('05:00:02')
    expect(crumbTime('soon', 'UTC')).toBe('soon')
  })
})
