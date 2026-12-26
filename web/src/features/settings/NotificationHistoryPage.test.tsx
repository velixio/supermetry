import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const mutate = vi.fn()
const incident = { id: 6, alert_id: 8, site_id: 4, group_key: 'metric', severity: 'critical', opened_at: '2026-10-12T09:00:00Z', resolved_at: '2026-10-12T09:40:00Z', last_value: 3, peak_value: 17, threshold: 10, notified_at: '2026-10-12T09:01:00Z' }
vi.mock('@/features/apps/alerts/IncidentList', async (original) => ({
  ...await original<typeof import('@/features/apps/alerts/IncidentList')>(),
  useIncidents: (_site: number, _org: number, alertId?: number) => ({ data: alertId === 8 ? { data: [incident] } : undefined }),
}))
const shown = vi.hoisted(() => ({ deliveries: true }))
vi.mock('./notificationHistoryApi', async (original) => ({
  ...await original<typeof import('./notificationHistoryApi')>(),
  useNotificationHistory: () => ({ data: { data: !shown.deliveries ? [] : [
    { id: 1, alert_id: 8, site_id: 4, channel_id: 2, channel_kind: 'email', channel_name: 'Owners', status: 'failed', attempts: 3, error_text: 'set SMTP recipient: 550 unknown', recipients_failed: 2, recipients_total: 5, fired_at: '2026-10-12T10:00:00Z', created_at: '2026-10-12T10:00:00Z', updated_at: '2026-10-12T10:00:00Z' },
    { id: 3, alert_id: 8, site_id: 4, channel_id: 0, channel_kind: 'none', channel_name: 'Silenced', status: 'suppressed', attempts: 0, error_text: 'silenced: deploy', fired_at: '2026-10-12T12:00:00Z', created_at: '2026-10-12T12:00:00Z', updated_at: '2026-10-12T12:00:00Z' },
    { id: 4, alert_id: 8, site_id: 4, channel_id: 5, channel_kind: 'pagerduty', channel_name: 'On call', status: 'succeeded', attempts: 1, fired_at: '2026-10-12T12:30:00Z', created_at: '2026-10-12T12:30:00Z', updated_at: '2026-10-12T12:30:00Z' },
    { id: 5, source: 'issue_webhook', events: 12, alert_id: 0, site_id: 4, channel_id: 6, channel_kind: 'pagerduty', channel_name: 'Night shift', status: 'failed', attempts: 1, error_text: 'PagerDuty rejected the event with status 400', fired_at: '2026-10-12T13:00:00Z', last_attempt_at: '2026-10-12T13:00:00Z', created_at: '2026-10-12T08:00:00Z', updated_at: '2026-10-12T13:00:00Z' },
    { id: 2, alert_id: 9, site_id: 4, channel_id: 3, channel_kind: 'slack', channel_name: 'Incidents', status: 'succeeded', attempts: 1, fired_at: '2026-10-12T11:00:00Z', created_at: '2026-10-12T11:00:00Z', updated_at: '2026-10-12T11:00:00Z' },
  ] }, isPending: false, error: null, hasNextPage: false, isFetchNextPageError: false, isFetchingNextPage: false }),
  useRetryNotification: () => ({ mutate, isPending: false, error: null }),
}))

import { NotificationHistoryPage } from './NotificationHistoryPage'

describe('NotificationHistoryPage', () => {
  beforeEach(() => { mutate.mockClear(); shown.deliveries = true })
  afterEach(cleanup)

  it('shows text statuses and retries only failed deliveries', () => {
    render(<NotificationHistoryPage timezone="Asia/Kathmandu" siteId={4} orgId={3} filters={{}} onFilters={() => undefined} />)
    expect(screen.getAllByText('failed').length).toBe(2)
    expect(screen.getAllByText('succeeded').length).toBe(2)
    expect(screen.getAllByRole('button', { name: 'Retry delivery' })).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: 'Retry delivery' }))
    expect(mutate).toHaveBeenCalledWith(1)
  })

  it('says how many recipients of an email failed', () => {
    render(<NotificationHistoryPage timezone="Asia/Kathmandu" siteId={4} orgId={3} filters={{}} onFilters={() => undefined} />)
    expect(screen.getByText('Owners').closest('li')).toHaveTextContent('2 of 5 recipients failed · set SMTP recipient: 550 unknown')
    expect(screen.getAllByText(/recipients failed/)).toHaveLength(1)
  })

  it('shows a channel that did not get issue webhooks, without an alert or a retry', () => {
    render(<NotificationHistoryPage timezone="Asia/Kathmandu" siteId={4} orgId={3} filters={{}} onFilters={() => undefined} />)
    const row = screen.getByText('Night shift').closest('li')!
    expect(row).toHaveTextContent('Issue webhook · 12 events not delivered · Since Mon, 12 Oct 2026, 13:45 · Last Mon, 12 Oct 2026, 18:45')
    expect(row).toHaveTextContent('PagerDuty rejected the event with status 400')
    expect(within(row).queryByRole('button')).toBeNull()
    expect(screen.queryByText('Alert 0')).toBeNull()
  })

  it('reports filter changes to URL state owner', () => {
    const onFilters = vi.fn()
    render(<NotificationHistoryPage timezone="Asia/Kathmandu" siteId={4} orgId={3} filters={{}} onFilters={onFilters} />)
    fireEvent.change(screen.getByLabelText('Status'), { target: { value: 'failed' } })
    expect(onFilters).toHaveBeenCalledWith({ status: 'failed' })
  })

  it('labels suppressed and PagerDuty rows, and shows the incidents of a filtered rule', () => {
    render(<NotificationHistoryPage timezone="Asia/Kathmandu" siteId={4} orgId={3} filters={{ alertId: 8 }} onFilters={() => undefined} />)
    expect(screen.getByText('suppressed')).toBeVisible()
    // The row of a silence says so once: no channel name and no channel type beside the status.
    const silenced = screen.getByText('suppressed').closest('li')!
    expect(within(silenced).queryByText(/silenced/i)).not.toBeInTheDocument()
    expect(within(silenced).getAllByText(/suppressed/i)).toHaveLength(1)
    // Only the reason that a person wrote, without the word of the server.
    expect(within(silenced).getByText('deploy')).toBeVisible()
    expect(screen.getAllByText('Suppressed').length).toBeGreaterThan(0)
    expect(screen.getAllByText('PagerDuty', { selector: 'span' })).toHaveLength(2)
    const incidents = screen.getByRole('list', { name: 'Incidents' })
    expect(incidents).toHaveTextContent('Resolved')
    expect(incidents).toHaveTextContent('Peak 17')
  })

  it('names the zone of the project once, for deliveries or incidents', () => {
    const lines = (alertId?: number) => {
      cleanup()
      render(<NotificationHistoryPage timezone="Asia/Kathmandu" siteId={4} orgId={3} filters={{ alertId }} onFilters={() => undefined} />)
      return screen.queryAllByText('Times in Asia/Kathmandu').length
    }
    expect(lines()).toBe(1)
    expect(lines(8)).toBe(1)
    shown.deliveries = false
    expect(lines(8)).toBe(1)
    expect(lines()).toBe(0)
  })

  it('filters the list to one rule from its alert link', () => {
    const onFilters = vi.fn()
    render(<NotificationHistoryPage timezone="Asia/Kathmandu" siteId={4} orgId={3} filters={{}} onFilters={onFilters} />)
    fireEvent.click(screen.getByRole('button', { name: 'Alert 9' }))
    expect(onFilters).toHaveBeenCalledWith({ alertId: 9 })
  })
})
