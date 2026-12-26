import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))

import { SilencesPage } from './SilencesPage'

const rule = { id: 5, site_id: 7, kind: 'app_rule', name: 'Crash rate', channel_ids: [], enabled: true, threshold: 0, created_at: '2026-11-01T00:00:00Z' }
const silence = { id: 3, site_id: 7, kind: 'maintenance', weekdays: [0], start_time: '02:00', duration_minutes: 120, tz: 'Europe/Berlin', starts_at: '2026-11-01T00:00:00Z', reason: 'weekly deploy', created_at: '2026-11-01T00:00:00Z' }

function renderPage(canEdit = true, siteTimezone = 'Europe/Berlin') {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <SilencesPage siteId={7} orgId={3} siteTimezone={siteTimezone} canEdit={canEdit} />
    </QueryClientProvider>,
  )
}

describe('SilencesPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    privateRequest.mockImplementation((method: string, path: string) => {
      if (method === 'GET') return Promise.resolve({ data: path.endsWith('/alerts') ? [rule] : [silence] })
      return Promise.resolve({})
    })
  })
  afterEach(cleanup)

  it('lists silences and deletes one', async () => {
    renderPage()
    await screen.findByText(/weekly deploy/)
    const list = screen.getByRole('list', { name: 'Silences' })
    expect(within(list).getByText('All rules')).toBeInTheDocument()
    expect(within(list).getByText(/Every Sun at 02:00 for 120 min \(Europe\/Berlin\) · weekly deploy/)).toBeInTheDocument()
    fireEvent.click(within(list).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('DELETE', '/api/private/sites/7/alert-silences/3', { orgId: 3 }))
  })

  it('names the zone of the project only above a one-off silence, and that of a window in its row', async () => {
    renderPage(true, 'Asia/Kathmandu')
    const row = await screen.findByText(/weekly deploy/)
    expect(row).toHaveTextContent('02:00 for 120 min (Europe/Berlin)')
    expect(screen.queryByText(/^Times in/)).not.toBeInTheDocument()
    cleanup()
    const oneOff = { ...silence, id: 4, kind: 'silence', starts_at: '2026-11-20T10:00:00Z', ends_at: '2026-11-20T12:00:00Z', reason: 'move' }
    privateRequest.mockImplementation((_method: string, path: string) => Promise.resolve({ data: path.endsWith('/alerts') ? [rule] : [silence, oneOff] }))
    renderPage(true, 'Asia/Kathmandu')
    expect(await screen.findAllByText('Times in Asia/Kathmandu')).toHaveLength(1)
    expect(screen.getByText(/· move/)).toHaveTextContent(/20 Nov 2026, 15:45 until .*20 Nov 2026, 17:45/)
    expect(screen.getByText(/weekly deploy/)).toHaveTextContent('02:00 for 120 min (Europe/Berlin)')
  })

  it('builds a weekly maintenance window and previews the next two occurrences in the site zone', async () => {
    renderPage()
    await screen.findByText(/weekly deploy/)
    await screen.findByRole('option', { name: 'Crash rate' })
    fireEvent.change(screen.getByLabelText('Type'), { target: { value: 'maintenance' } })
    fireEvent.change(screen.getByLabelText('Applies to'), { target: { value: '5' } })
    const preview = screen.getByRole('status', { name: 'Next occurrences' })
    expect(within(preview).getByText('Next occurrences (Europe/Berlin)')).toBeInTheDocument()
    expect(within(preview).getAllByRole('listitem')).toHaveLength(2)
    expect(preview).toHaveTextContent('Sun')
    expect(preview).toHaveTextContent('02:00')
    fireEvent.click(screen.getByRole('button', { name: 'Create silence' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/sites/7/alert-silences', {
      orgId: 3,
      body: { kind: 'maintenance', reason: '', alert_id: 5, weekdays: [0], start_time: '02:00', duration_minutes: 120, tz: 'Europe/Berlin' },
    }))
  })

  it('shows and takes the times of a silence in the zone of the project, not of the browser', async () => {
    const once = { ...silence, id: 4, kind: 'silence', starts_at: '2026-11-15T02:45:00Z', ends_at: '2026-11-15T04:45:00Z', reason: 'move' }
    privateRequest.mockImplementation((method: string, path: string) => Promise.resolve(method === 'GET' ? { data: path.endsWith('/alerts') ? [rule] : [once] } : {}))
    renderPage(true, 'Asia/Kathmandu')
    expect(await screen.findByText(/15 Nov 2026, 08:30 until .*15 Nov 2026, 10:30 · move/)).toBeInTheDocument()
    expect(screen.getByText('Times are in the time zone of the project, Asia/Kathmandu.')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText(/^Starts/), { target: { value: '2026-11-15T08:30' } })
    fireEvent.change(screen.getByLabelText('Ends'), { target: { value: '2026-11-15T10:30' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create silence' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/sites/7/alert-silences', {
      orgId: 3, body: { kind: 'silence', reason: '', starts_at: '2026-11-15T02:45:00.000Z', ends_at: '2026-11-15T04:45:00.000Z' },
    }))
  })

  it('reads times in UTC, and says so, when the browser does not know the zone of the project', async () => {
    renderPage(true, 'Mars/Olympus')
    expect(await screen.findByText('Times are in the time zone of the project, UTC.')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Ends'), { target: { value: '2026-11-15T10:30' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create silence' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/sites/7/alert-silences', {
      orgId: 3, body: { kind: 'silence', reason: '', starts_at: undefined, ends_at: '2026-11-15T10:30:00.000Z' },
    }))
  })

  it('names the zone in which the end of a repeated window is read', async () => {
    renderPage(true, 'Asia/Kathmandu')
    fireEvent.change(await screen.findByLabelText('Type'), { target: { value: 'maintenance' } })
    const until = screen.getByLabelText(/^Repeat until/)
    expect(until).toHaveAccessibleDescription('Time zone · Asia/Kathmandu')
    fireEvent.change(screen.getByLabelText('Time zone'), { target: { value: 'Europe/Berlin' } })
    expect(until).toHaveAccessibleDescription('Time zone · Europe/Berlin')
    fireEvent.change(screen.getByLabelText('Time zone'), { target: { value: 'Europe/Ber' } })
    expect(until).toHaveAccessibleDescription('Time zone · Asia/Kathmandu')
  })

  it('does not take a time that the clocks skip', async () => {
    renderPage()
    const ends = await screen.findByLabelText('Ends')
    fireEvent.change(ends, { target: { value: '2027-03-28T02:30' } })
    expect(ends).toBeInvalid()
    expect(ends).toHaveAccessibleDescription(/^This time does not exist/)
    fireEvent.click(screen.getByRole('button', { name: 'Create silence' }))
    expect(privateRequest).not.toHaveBeenCalledWith('POST', expect.anything(), expect.anything())
    fireEvent.change(ends, { target: { value: '2027-03-28T03:00' } })
    expect(ends).toBeValid()
    fireEvent.click(screen.getByRole('button', { name: 'Create silence' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/sites/7/alert-silences', {
      orgId: 3, body: { kind: 'silence', reason: '', starts_at: undefined, ends_at: '2027-03-28T01:00:00.000Z' },
    }))
  })

  it.each([['Starts', 'silence'], ['Ends', 'silence'], ['Repeat until', 'maintenance']])('does not send a silence without the time in %s that it cannot read', async (label, kind) => {
    renderPage()
    fireEvent.change(await screen.findByLabelText('Type'), { target: { value: kind } })
    if (kind === 'silence') fireEvent.change(screen.getByLabelText('Ends'), { target: { value: '2030-05-06T10:00' } })
    const field = screen.getByLabelText(new RegExp(`^${label}`), { selector: '[type=datetime-local]' })
    fireEvent.change(field, { target: { value: '20266-05-06T10:00' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create silence' }))
    fireEvent.submit(field.closest('form')!)
    expect(field).toHaveAccessibleDescription(/^Enter a full date and time/)
    expect(privateRequest).not.toHaveBeenCalledWith('POST', expect.anything(), expect.anything())
  })

  it('forgets half a date when the type changes, because the new field is empty', async () => {
    renderPage()
    const kind = await screen.findByLabelText('Type')
    for (const label of ['Starts', 'Ends']) {
      const field = screen.getByLabelText(new RegExp(`^${label}`), { selector: '[type=datetime-local]' })
      // jsdom has no fields for day, month and year.
      Object.defineProperty(field, 'validity', { value: Object.create(Object.getPrototypeOf((field as HTMLInputElement).validity), { badInput: { value: true } }) })
      fireEvent.keyUp(field, { key: '2' })
    }
    fireEvent.change(kind, { target: { value: 'maintenance' } })
    expect(screen.getByLabelText(/^Repeat until/)).toBeValid()
    fireEvent.click(screen.getByRole('button', { name: 'Create silence' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/sites/7/alert-silences', { orgId: 3, body: expect.not.objectContaining({ ends_at: expect.anything() }) }))
    fireEvent.change(kind, { target: { value: 'silence' } })
    expect(screen.getByLabelText(/^Starts/, { selector: '[type=datetime-local]' })).toBeValid()
  })

  it('hides the form and delete from viewers', async () => {
    renderPage(false)
    await screen.findByText(/weekly deploy/)
    expect(screen.queryByRole('button', { name: 'Create silence' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Delete' })).not.toBeInTheDocument()
  })
})
