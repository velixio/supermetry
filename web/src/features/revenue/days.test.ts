import { describe, expect, it } from 'vitest'

import { revenueDays } from './days'

const base = { range: { from: '2026-03-07', to: '2026-03-10' }, limit: 400, timezone: 'UTC', now: new Date('2026-06-01T12:00:00Z') }

describe('revenueDays', () => {
  it('keeps days without revenue', () => {
    expect(revenueDays({ ...base, rows: [{ time: '2026-03-08', total_revenue: 60 }, { time: '2026-03-10', total_revenue: 5 }] })).toEqual([
      { day: '2026-03-07', revenue: 0 }, { day: '2026-03-08', revenue: 60 }, { day: '2026-03-09', revenue: 0 }, { day: '2026-03-10', revenue: 5 },
    ])
  })

  it('matches the comparison by the place of the day, not of the row', () => {
    const days = revenueDays({
      ...base,
      rows: [{ time: '2026-03-08', total_revenue: 60 }],
      comparison: { range: { from: '2026-03-03', to: '2026-03-06' }, rows: [{ time: '2026-03-06', total_revenue: 9 }] },
    })
    expect(days.map((day) => day.comparison)).toEqual([0, 0, 0, 9])
  })

  it('skips a leap day in the comparison year', () => {
    const days = revenueDays({
      ...base, rows: [], range: { from: '2025-02-28', to: '2025-03-01' },
      comparison: {
        mode: 'previous_year', range: { from: '2024-02-28', to: '2024-03-01' },
        rows: [{ time: '2024-02-29', total_revenue: 9 }, { time: '2024-03-01', total_revenue: 17 }],
      },
    })
    expect(days.map((day) => day.comparison)).toEqual([0, 17])
  })

  it('ends today in the time zone of the project', () => {
    const now = new Date('2026-03-08T20:00:00Z')
    expect(revenueDays({ ...base, rows: [], now }).at(-1)?.day).toBe('2026-03-08')
    expect(revenueDays({ ...base, rows: [], now, timezone: 'Asia/Tokyo' }).at(-1)?.day).toBe('2026-03-09')
  })

  it('shows no empty days after the last row of a cut answer', () => {
    const rows = [{ time: '2026-03-07', total_revenue: 1 }, { time: '2026-03-08', total_revenue: 2 }]
    expect(revenueDays({ ...base, rows, limit: 2 }).map((day) => day.day)).toEqual(['2026-03-07', '2026-03-08'])
  })
})
