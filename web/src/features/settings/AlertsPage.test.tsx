import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { del, get, patch, post, useGoals } = vi.hoisted(() => ({
  del: vi.fn(),
  get: vi.fn(),
  patch: vi.fn(),
  post: vi.fn(),
  useGoals: vi.fn(),
}))

vi.mock('@/lib/api', () => ({ api: { DELETE: del, GET: get, PATCH: patch, POST: post } }))
vi.mock('@/features/goals/api', () => ({ useGoals }))
vi.mock('@tanstack/react-router', () => ({
  Link: ({ children, to, params }: { children: React.ReactNode; to: string; params: Record<string, string> }) => <a href={Object.entries(params).reduce((href, [key, value]) => href.replace('$' + key, value), to)}>{children}</a>,
}))

import { AlertsPage } from './AlertsPage'

function renderPage(orgSlug?: string) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <AlertsPage orgId={3} orgSlug={orgSlug} siteId={7} />
    </QueryClientProvider>,
  )
}

describe('AlertsPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    useGoals.mockReturnValue({
      data: [{ id: 11, site_id: 7, kind: 'page', match: 'exact', value: '/thanks', name: 'Signup complete' }],
      isPending: false,
    })
    get.mockImplementation((path: string) => Promise.resolve({
      data: path.endsWith('/channels')
        ? { data: [{ id: 8, org_id: 3, kind: 'email', name: 'Operations', enabled: true, config: { recipients: ['ops@example.com'] }, created_at: '2026-10-08T00:00:00Z' }] }
        : { data: [] },
      response: { ok: true, status: 200 },
    }))
    post.mockResolvedValue({ data: {}, response: { ok: true, status: 201 } })
    patch.mockResolvedValue({ data: {}, response: { ok: true, status: 200 } })
    del.mockResolvedValue({ data: {}, response: { ok: true, status: 204 } })
  })

  afterEach(cleanup)

  it('creates an enabled goal alert for selected notification channels', async () => {
    renderPage()
    await screen.findByText('No alerts yet.')
    fireEvent.click(screen.getByRole('button', { name: 'Create alert' }))
    fireEvent.change(screen.getByLabelText('Alert type'), { target: { value: 'goal_reached' } })
    fireEvent.change(screen.getByLabelText('Goal'), { target: { value: '11' } })
    fireEvent.change(screen.getByLabelText('Threshold'), { target: { value: '25' } })
    fireEvent.click(screen.getByRole('checkbox', { name: 'Operations' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save alert' }))

    await waitFor(() => expect(post).toHaveBeenCalledWith(
      '/api/private/sites/7/alerts',
      expect.objectContaining({
        body: {
          kind: 'goal_reached',
          threshold: 25,
          goal_id: 11,
          channel_ids: [8],
          enabled: true,
        },
      }),
    ))
  })

  it('names an alert by its goal and deletes it only after a question', async () => {
    let alerts = [
      { id: 4, kind: 'goal_reached', goal_id: 11, threshold: 25, channel_ids: [8], enabled: true },
      { id: 5, kind: 'traffic_spike', threshold: 2, channel_ids: [8], enabled: true },
    ]
    get.mockImplementation(async (path: string) => ({ data: { data: path.endsWith('/alerts') ? alerts : [] }, response: { ok: true, status: 200 } }))
    del.mockResolvedValueOnce({ error: { detail: 'The server is busy' }, response: { ok: false, status: 503 } })
    renderPage()
    expect(await screen.findByRole('heading', { name: 'Goal reached: Signup complete' })).toBeVisible()
    expect(screen.getByRole('button', { name: 'Edit Traffic spike, threshold 2' })).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Delete Goal reached: Signup complete, threshold 25' }))
    const dialog = await screen.findByRole('alertdialog', { name: 'Delete the alert "Goal reached: Signup complete, threshold 25"?' })
    expect(dialog).toHaveTextContent('Its past deliveries stay')
    expect(del).not.toHaveBeenCalled()

    // A failure shows in the question, not behind it.
    fireEvent.click(screen.getByRole('button', { name: 'Delete alert' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('The server is busy')
    alerts = alerts.slice(1)
    fireEvent.click(screen.getByRole('button', { name: 'Delete alert' }))
    await waitFor(() => expect(screen.queryByRole('heading', { name: /Goal reached/ })).not.toBeInTheDocument())
    expect(del).toHaveBeenLastCalledWith('/api/private/sites/7/alerts/4', expect.anything())
    await waitFor(() => expect(screen.getByRole('heading', { level: 1 })).toHaveFocus())
  })

  it('labels disabled notification channels without selecting them automatically', async () => {
    get.mockImplementation(async (path: string) => ({
      data: path.endsWith('/channels')
        ? { data: [{ id: 8, name: 'Telegram ops', enabled: false }] }
        : path.endsWith('/alerts') ? { data: [] } : [],
      response: { ok: true, status: 200 },
    }))
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Create alert' }))
    expect(screen.getByText('Telegram ops (disabled)')).toBeVisible()
    expect(screen.getByLabelText('Telegram ops')).not.toBeChecked()
    expect(screen.getByLabelText('Telegram ops')).toBeDisabled()
  })

  it('explains each alert threshold in its actual evaluation window', async () => {
    renderPage()
    await screen.findByText('No alerts yet.')
    fireEvent.click(screen.getByRole('button', { name: 'Create alert' }))

    expect(screen.getByText('Active visitors, last 60 minutes.')).toBeVisible()
    fireEvent.change(screen.getByLabelText('Alert type'), { target: { value: 'traffic_drop' } })
    expect(screen.getByText('% of visitors vs the same 24 h last week and the median of up to four weeks. Drops that could be due to chance are ignored, so a site with only a few visitors a day may get no alert.')).toBeVisible()
    expect(screen.getByLabelText('Threshold')).toHaveAccessibleDescription(/a site with only a few visitors a day may get no alert/)
    fireEvent.change(screen.getByLabelText('Alert type'), { target: { value: 'goal_reached' } })
    expect(screen.getByText('Conversions today.')).toBeVisible()
  })


  it('keeps the three web kinds for a web site', async () => {
    renderPage()
    await screen.findByText('No alerts yet.')
    fireEvent.click(screen.getByRole('button', { name: 'Create alert' }))
    const options = Array.from(screen.getByLabelText('Alert type').querySelectorAll('option')).map((option) => option.value)
    expect(options).toEqual(['traffic_spike', 'traffic_drop', 'goal_reached'])
  })



  it('links to creating a channel when the alert dialog has none', async () => {
    get.mockImplementation(async (path: string) => ({ data: path.endsWith('/alerts') || path.endsWith('/channels') ? { data: [] } : [], response: { ok: true, status: 200 } }))
    renderPage('acme')
    await screen.findByText('No alerts yet.')
    fireEvent.click(screen.getByRole('button', { name: 'Create alert' }))
    expect(await screen.findByRole('link', { name: 'Create a channel' })).toHaveAttribute('href', '/app/acme/settings/notifications')
  })

  describe('with a selected channel that was deleted', () => {
    const channel = (id: number, name: string) => ({ id, name, enabled: true })
    const answer = (channels: () => Promise<unknown>) => get.mockImplementation(async (path: string) => ({
      data: path.endsWith('/channels')
        ? { data: await channels() }
        : path.endsWith('/alerts') ? { data: [{ id: 5, kind: 'traffic_spike', threshold: 2, channel_ids: [8, 9], enabled: true }] } : [],
      response: { ok: true, status: 200 },
    }))
    const edit = async () => fireEvent.click(await screen.findByRole('button', { name: 'Edit Traffic spike, threshold 2' }))

    it('says so and saves without it', async () => {
      answer(async () => [channel(8, 'Operations')])
      renderPage()
      await edit()
      expect(await screen.findByText('1 selected channel is no longer available. It is removed when you save.')).toBeVisible()
      fireEvent.click(screen.getByRole('button', { name: 'Save alert' }))
      await waitFor(() => expect(patch).toHaveBeenCalledWith('/api/private/sites/7/alerts/5', expect.objectContaining({
        body: expect.objectContaining({ channel_ids: [8] }),
      })))
    })

    it('asks for another channel when none is left', async () => {
      answer(async () => [channel(10, 'Other')])
      renderPage()
      await edit()
      expect(await screen.findByText('2 selected channels are no longer available. They are removed when you save.')).toBeVisible()
      expect(screen.getByText('Select a channel to save.')).toBeVisible()
      expect(screen.getByRole('button', { name: 'Save alert' })).toBeDisabled()
      fireEvent.click(screen.getByRole('checkbox', { name: 'Other' }))
      fireEvent.click(screen.getByRole('button', { name: 'Save alert' }))
      await waitFor(() => expect(patch).toHaveBeenCalledWith('/api/private/sites/7/alerts/5', expect.objectContaining({
        body: expect.objectContaining({ channel_ids: [10] }),
      })))
    })

    // The list may be older than the alert, so it is read again first.
    it('waits for a new list of channels before it says that one is gone', async () => {
      let list = [channel(8, 'Operations')]
      let release = () => {}
      let wait: Promise<void> | undefined
      answer(async () => { await wait; return list })
      renderPage()
      await screen.findByRole('button', { name: 'Edit Traffic spike, threshold 2' })
      await waitFor(() => expect(get.mock.calls.filter(([path]) => String(path).endsWith('/channels'))).toHaveLength(1))
      wait = new Promise((resolve) => { release = resolve })
      list = [channel(8, 'Operations'), channel(9, 'New hook')]
      await edit()
      expect(await screen.findByRole('checkbox', { name: 'Operations' })).toBeChecked()
      expect(screen.queryByText(/no longer available/)).not.toBeInTheDocument()
      release()
      expect(await screen.findByRole('checkbox', { name: 'New hook' })).toBeChecked()
      expect(screen.queryByText(/no longer available/)).not.toBeInTheDocument()
    })
  })
})
