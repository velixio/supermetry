import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))

import { MonitorsPage, describeSchedule } from './MonitorsPage'

const monitor = {
  id: 4, slug: 'nightly', environment: 'production', schedule_type: 'interval', schedule: '2 hour', timezone: 'UTC',
  checkin_margin_minutes: 5, max_runtime_minutes: 30, failure_threshold: 1, recovery_threshold: 1,
  status: 'missed', next_expected_at: '2026-11-20T12:00:00Z', last_checkin_at: '2026-11-20T10:00:00Z', refused_settings: null as string | null,
}

function renderPage(canEdit = true) {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MonitorsPage siteId={7} timezone="Asia/Kathmandu" canEdit={canEdit} />
    </QueryClientProvider>,
  )
}

describe('MonitorsPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    privateRequest.mockImplementation((method: string) => Promise.resolve(method === 'GET' ? { monitors: [monitor] } : monitor))
  })
  afterEach(() => { cleanup(); vi.useRealTimers() })

  it('lists a monitor with its status and schedule, and disables it', async () => {
    renderPage()
    const card = await screen.findByRole('region', { name: 'Monitor nightly (production)' })
    expect(within(card).getByText(/Missed · every 2 hours/)).toBeInTheDocument()
    // 10:00 and 12:00 UTC, in the zone of the project.
    expect(card).toHaveTextContent(/20 Nov 2026, 15:45.*20 Nov 2026, 17:45/)
    fireEvent.click(within(card).getByRole('button', { name: 'Disable' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PATCH', '/api/private/sites/7/app/monitors/4', { body: { disabled: true } }))
  })

  it('names the zone of the project once if a check-in is shown, and always that of a cron schedule', async () => {
    const cron = { ...monitor, schedule_type: 'crontab', schedule: '0 3 * * *', timezone: 'Europe/Berlin' }
    const show = async (...monitors: object[]) => {
      cleanup()
      privateRequest.mockResolvedValue({ monitors })
      renderPage()
      await screen.findAllByRole('region')
      return screen.queryAllByText('Times in Asia/Kathmandu').length
    }
    expect(await show(cron, { ...cron, id: 5, slug: 'own', timezone: 'Asia/Kathmandu' })).toBe(1)
    expect(screen.getByText(/0 3 \* \* \* \(Europe\/Berlin\)/)).toBeInTheDocument()
    expect(screen.getByText(/0 3 \* \* \* \(Asia\/Kathmandu\)/)).toBeInTheDocument()
    expect(await show({ ...cron, last_checkin_at: null })).toBe(1)
    expect(await show({ ...cron, next_expected_at: null })).toBe(1)
    expect(await show({ ...cron, last_checkin_at: null, next_expected_at: null })).toBe(0)
    // Disabled: the next check-in is not shown.
    expect(await show({ ...cron, last_checkin_at: null, status: 'disabled' })).toBe(0)
  })

  it('asks before it deletes a monitor, and says what goes with it', async () => {
    renderPage()
    expect(screen.getByRole('status')).toHaveTextContent('Loading monitors…')
    fireEvent.click(await screen.findByRole('button', { name: 'Delete monitor nightly (production)' }))
    const dialog = await screen.findByRole('alertdialog', { name: 'Delete monitor nightly (production)' })
    expect(dialog).toHaveAccessibleDescription(/history of its check-ins is deleted too.*open incident closes only if the alert rule also notifies when it resolves/)
    expect(privateRequest).not.toHaveBeenCalledWith('DELETE', expect.anything())
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument())
    fireEvent.click(screen.getByRole('button', { name: 'Delete monitor nightly (production)' }))
    fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('DELETE', '/api/private/sites/7/app/monitors/4'))
  })

  it('tells the same job in two environments apart', async () => {
    privateRequest.mockResolvedValue({ monitors: [monitor, { ...monitor, id: 5, environment: 'staging' }] })
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete monitor nightly (staging)' }))
    expect(await screen.findByRole('alertdialog', { name: 'Delete monitor nightly (staging)' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('DELETE', '/api/private/sites/7/app/monitors/5'))
  })

  it.each([['the title of the page', true], ['its button', false]])('moves the focus after the deletion to %s (deleted: %s)', async (_place, works) => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    let end = () => {}
    let list = [monitor]
    privateRequest.mockImplementation((method: string) => {
      if (method === 'GET') return Promise.resolve({ monitors: list })
      return new Promise((resolve, reject) => { end = () => { if (works) { list = []; resolve(undefined) } else reject(new Error('busy')) } })
    })
    renderPage()
    const button = await screen.findByRole('button', { name: 'Delete monitor nightly (production)' })
    button.focus()
    fireEvent.click(button)
    fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(button).toHaveFocus())
    // The answer comes after the dialog has stopped looking after the focus.
    await act(async () => { await vi.advanceTimersByTimeAsync(11_000) })
    // A browser takes the focus from a disabled button; jsdom does not.
    expect(button).toBeEnabled()
    expect(button).toHaveAttribute('aria-disabled', 'true')
    end()
    if (works) await waitFor(() => expect(screen.getByRole('heading', { level: 1 })).toHaveFocus())
    else {
      expect(await screen.findByRole('alert')).toHaveTextContent('busy')
      expect(button).toHaveFocus()
    }
  })

  it('hides the actions from viewers and shows the empty state', async () => {
    renderPage(false)
    expect(await screen.findByRole('region', { name: 'Monitor nightly (production)' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Delete/ })).not.toBeInTheDocument()
    cleanup()
    privateRequest.mockResolvedValue({ monitors: [] })
    renderPage()
    expect(await screen.findByText(/No monitors yet/)).toBeInTheDocument()
  })

  it('says which sent setting a monitor did not take', async () => {
    privateRequest.mockResolvedValue({ monitors: [
      monitor,
      { ...monitor, id: 5, slug: 'zone', refused_settings: 'timezone' },
      { ...monitor, id: 6, slug: 'cron', refused_settings: 'schedule' },
    ] })
    renderPage(false)
    expect(await screen.findByRole('region', { name: 'Monitor zone (production)' })).toHaveTextContent('The time zone that a check-in sent, or that the monitor has, cannot be used. The monitor keeps the one it has.')
    expect(screen.getByRole('region', { name: 'Monitor cron (production)' })).toHaveTextContent('A check-in sent a schedule that cannot be used. The monitor keeps its old schedule.')
    expect(screen.getByRole('region', { name: 'Monitor nightly (production)' })).not.toHaveTextContent('cannot be used')
  })

  it('describes schedules', () => {
    expect(describeSchedule({ schedule_type: 'interval', schedule: '1 day', timezone: 'UTC' })).toBe('every day')
    expect(describeSchedule({ schedule_type: 'crontab', schedule: '*/5 * * * *', timezone: 'Europe/Berlin' })).toBe('*/5 * * * * (Europe/Berlin)')
  })
})
