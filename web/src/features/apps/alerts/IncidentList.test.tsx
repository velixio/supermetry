import '@testing-library/jest-dom/vitest'

import { cleanup, render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { switchLocale } from '@/lib/i18n'

import { measured } from './ruleTypes'
import { IncidentList, type AlertIncident } from './IncidentList'

const base: AlertIncident = { id: 1, alert_id: 4, site_id: 2, group_key: 'metric', severity: 'critical', opened_at: '2026-11-20T10:00:00Z', last_value: 12, peak_value: 31, threshold: 10 }

describe('IncidentList', () => {
  afterEach(cleanup)

  it('shows opened and resolved times, the peak and whether a notice went out', () => {
    render(<IncidentList timezone="Asia/Kathmandu" incidents={[
      { ...base, resolved_at: '2026-11-20T10:40:00Z', notified_at: '2026-11-20T10:01:00Z' },
      { ...base, id: 2, severity: 'warning' },
    ]} />)
    const rows = within(screen.getByRole('list', { name: 'Incidents' })).getAllByRole('listitem')
    expect(rows).toHaveLength(2)
    expect(rows[0]).toHaveTextContent('Resolved')
    expect(rows[0]).toHaveTextContent('Peak 31')
    // 10:00 and 10:40 UTC, in the zone of the project.
    expect(rows[0]).toHaveTextContent(/20 Nov 2026, 15:45.*20 Nov 2026, 16:25/)
    expect(rows[0]).toHaveTextContent(/Notified/)
    expect(rows[1]).toHaveTextContent('Open')
    expect(rows[1]).toHaveTextContent('No notice sent')
  })

  it('names the severity and what the incident is about', () => {
    render(<IncidentList timezone="Asia/Kathmandu" incidents={[
      { ...base, group_key: 'site' },
      { ...base, id: 2, severity: 'warning', group_key: 'release:shop@1.4.0' },
    ]} />)
    const [project, release] = within(screen.getByRole('list', { name: 'Incidents' })).getAllByRole('listitem')
    expect(within(project!).getByText('Critical')).toBeInTheDocument()
    expect(within(project!).getByText('Whole project')).toBeInTheDocument()
    expect(within(release!).getByText('Warning')).toBeInTheDocument()
    expect(within(release!).getByText('Release shop@1.4.0')).toBeInTheDocument()
  })

  it('writes the peak and the threshold in the chosen language, also of a resolved incident', async () => {
    await switchLocale('de')
    try {
      const long = { ...base, peak_value: 12345.5, threshold: 10000 }
      render(<IncidentList timezone="UTC" incidents={[long, { ...long, id: 2, resolved_at: '2026-11-20T10:40:00Z' }]} />)
      for (const row of screen.getAllByRole('listitem')) {
        expect(row).toHaveTextContent('12.345,5')
        expect(row).toHaveTextContent('10.000')
      }
    } finally {
      await switchLocale('en')
    }
  })

  it('rounds a computed peak and keeps the full value in the title', () => {
    render(<IncidentList timezone="UTC" incidents={[{ ...base, peak_value: 100 / 3, threshold: 10 }, { ...base, id: 2, peak_value: 31 }]} />)
    const [long, short] = screen.getAllByText(/Peak/)
    expect(long).toHaveTextContent('Peak 33.33 · Threshold 10')
    expect(long).toHaveAttribute('title', expect.stringContaining('Peak 33.3333333333 ·'))
    expect(short).not.toHaveAttribute('title')
  })

  it.each([
    [100 / 3, 10, '33.33'], [0.000523456, 0.0005, '0.00052'], [0.0005, 0.0001, '0.0005'], [1 / 3, 0.25, '0.33'], [99.997123, 99.995, '99.997'],
    [10.001, 10, '10.001'], [12345.678, 100, '12,345.68'], [0, 1, '0'], [-2.3456, 1, '-2.35'], [10, 10, '10'],
    [99.895, 99.9, '99.895'], [99.985, 99.99, '99.985'], [9.995, 10, '9.995'], [9.9999999, 10, '9.9999999'], [7.000000000000001, 7, '7'],
  ])('writes the peak %f of a limit of %f as %s', (peak, limit, text) => {
    expect(measured(peak, limit)).toBe(text)
  })

  it('has an empty state', () => {
    render(<IncidentList timezone="Asia/Kathmandu" incidents={[]} />)
    expect(screen.getByText('No incidents for this rule yet.')).toBeInTheDocument()
  })
})
