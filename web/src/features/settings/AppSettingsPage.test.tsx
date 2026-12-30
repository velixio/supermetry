import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))

import { pagesSettingsApp } from '@/messages/pagesSettingsApp'
import { AppSettingsPage } from './AppSettingsPage'

function renderPage(role = 'owner', timezone = 'UTC') {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <AppSettingsPage orgId={3} siteId={7} publicId="pub7" timezone={timezone} role={role} />
    </QueryClientProvider>,
  )
}

const base = {
  tag_allowlist: [], max_report_age_days: 7, environments: [],
  filter_extensions: true, filter_crawlers: true, filter_localhost: null, filter_localhost_default: false,
}

describe('AppSettingsPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    privateRequest.mockImplementation((method: string, path: string, options?: { body?: unknown }) => {
      if (path.endsWith('/app-settings')) {
        return Promise.resolve(method === 'PUT'
          ? { ...base, tag_allowlist: ['beta', 'stable'], max_report_age_days: 14, environments: ['prod'] }
          : { ...base, tag_allowlist: ['a'], max_report_age_days: 7, environments: [] })
      }
      if (path.endsWith('/app/rules')) return Promise.resolve({ ownership: [], grouping: [] })
      if (path.endsWith('/assignees')) return Promise.resolve({ members: [] })
      if (method === 'POST') return Promise.resolve({ key: 'smk_new', prefix: 'zzzz9999', previous_expires_at: '2026-11-22T00:00:00Z' })
      return Promise.resolve({ keys: [
        { prefix: 'abcd1234', created_at: '2026-11-01T00:00:00Z', expires_at: null },
        { prefix: 'old00000', created_at: '2026-10-01T00:00:00Z', expires_at: '2026-11-20T00:00:00Z' },
      ] })
    })
  })
  afterEach(cleanup)

  it('shows omitted files and items separately from SDK losses and keeps them after saving', async () => {
    const sentry_omissions = {
      unsupported_item: 12, attachment_limit: 13, attachment_content: 14, attachment_no_event: 15,
      attachment_symbolication: 16, sdk_discarded: 17,
    }
    privateRequest.mockImplementation((method: string, path: string) => {
      if (path.endsWith('/app-settings')) return Promise.resolve(method === 'GET' ? { ...base, sentry_omissions } : { ...base, tag_allowlist: ['saved'] })
      if (path.endsWith('/app/rules')) return Promise.resolve({ ownership: [], grouping: [] })
      return Promise.resolve({ keys: [], members: [] })
    })
    renderPage()
    await screen.findByRole('region', { name: 'Sentry omissions in the last 7 days' })
    expect(screen.getByText(/HTTP 200/)).toBeVisible()
    for (const [key, count] of Object.entries(sentry_omissions)) {
      const label = pagesSettingsApp.omissions.reasons[key as keyof typeof sentry_omissions]
      expect(screen.getByText(label).nextElementSibling).toHaveTextContent(String(count))
    }
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await screen.findByDisplayValue('saved')
    expect(screen.getByText(/Events the SDK reported discarding/)).toBeVisible()
  })

  it('hides the omissions section when there are no counts', async () => {
    renderPage()
    await screen.findByDisplayValue('a')
    expect(screen.queryByText(/Sentry omissions/)).not.toBeInTheDocument()
  })

  it('loads settings, saves parsed lists and shows the normalised response', async () => {
    renderPage()
    const tags = await screen.findByLabelText('Tag allowlist')
    await waitFor(() => expect(tags).toHaveValue('a'))
    fireEvent.change(tags, { target: { value: 'beta, stable\nbeta' } })
    fireEvent.change(screen.getByLabelText('Max report age (days)'), { target: { value: '14' } })
    fireEvent.change(screen.getByLabelText('Environments'), { target: { value: 'prod' } })
    fireEvent.change(screen.getByLabelText('Log retention (days)'), { target: { value: '3' } })
    fireEvent.change(screen.getByLabelText('Log records per day'), { target: { value: '1000' } })
    fireEvent.change(screen.getByLabelText('Metric points per day'), { target: { value: '0' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PUT', '/api/private/sites/7/app-settings', {
      orgId: 3,
      body: {
        tag_allowlist: ['beta', 'stable'], max_report_age_days: 14, environments: ['prod'],
        filter_extensions: true, filter_crawlers: true, filter_localhost: null, electron_symbols: true,
        performance_enabled: null, span_retention_days: 0,
        log_retention_days: 3, log_daily_quota: 1000, metric_daily_quota: 0,
      },
    }))
    await waitFor(() => expect(screen.getByLabelText('Tag allowlist')).toHaveValue('beta\nstable'))
  })

  it('shows the dates of the ingest keys in the zone of the project', async () => {
    const answer = privateRequest.getMockImplementation()!
    // 18:20 UTC is five minutes past midnight in Kathmandu, but the same day in India and every zone west of it.
    privateRequest.mockImplementation((method: string, path: string, options?: unknown) => path.endsWith('/ingest-keys') && method === 'GET'
      ? Promise.resolve({ keys: [{ prefix: 'old00000', created_at: '2026-10-01T18:20:00Z', expires_at: '2026-11-20T18:20:00Z' }] })
      : answer(method, path, options))
    renderPage('owner', 'Asia/Kathmandu')
    const key = (await screen.findByText('smk_old00000…')).closest('li')
    expect(key).toHaveTextContent('Oct 2, 2026')
    expect(key).toHaveTextContent('Nov 21, 2026')
  })

  it('saves the inbound filter switches; localhost stays on the server default until changed', async () => {
    renderPage()
    const extensions = await screen.findByRole('switch', { name: 'Browser extensions' })
    await waitFor(() => expect(extensions).toBeChecked())
    expect(screen.getByRole('switch', { name: 'Localhost' })).not.toBeChecked()
    expect(screen.getByText(/Server default: off/)).toBeInTheDocument()
    fireEvent.click(extensions)
    fireEvent.click(screen.getByRole('switch', { name: 'Crawlers' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PUT', '/api/private/sites/7/app-settings', expect.objectContaining({
      body: expect.objectContaining({ filter_extensions: false, filter_crawlers: false, filter_localhost: null }),
    })))
    fireEvent.click(screen.getByRole('switch', { name: 'Localhost' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(privateRequest).toHaveBeenLastCalledWith('PUT', '/api/private/sites/7/app-settings', expect.objectContaining({
      body: expect.objectContaining({ filter_localhost: true }),
    })))
    const symbols = screen.getByRole('switch', { name: "Fetch Electron's public symbols" })
    expect(symbols).toBeChecked()
    fireEvent.click(symbols)
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(privateRequest).toHaveBeenLastCalledWith('PUT', '/api/private/sites/7/app-settings', expect.objectContaining({
      body: expect.objectContaining({ electron_symbols: false }),
    })))
  })

  it('counts the user id in bytes, as the server does', async () => {
    privateRequest.mockImplementation((_: string, path: string) => Promise.resolve(path.endsWith('/app-settings') ? base : { keys: [] }))
    renderPage()
    const erase = await screen.findByRole('button', { name: 'Erase data' })
    const field = screen.getByLabelText('User id')
    // Nothing is cut off on its own: the rest could be the id of another user.
    expect(field).not.toHaveAttribute('maxlength')
    fireEvent.change(field, { target: { value: 'я'.repeat(256) } })
    expect(field).toBeValid()
    expect(erase).toBeEnabled()
    fireEvent.change(field, { target: { value: 'я'.repeat(257) } })
    expect(field).toBeInvalid()
    expect(field).toHaveAccessibleDescription(/The user id is too long: 514 bytes, and at most 512 are allowed. A letter outside the English alphabet takes 2 or more bytes./)
    expect(erase).toBeDisabled()
    fireEvent.change(field, { target: { value: ` ${'a'.repeat(512)} ` } })
    expect(field).toBeValid()
    expect(erase).toBeEnabled()
  })

  it('queues an erasure after confirmation, then shows pending progress and the final counts', async () => {
    let polls = 0
    privateRequest.mockImplementation((method: string, path: string) => {
      if (method === 'POST' && path.endsWith('/app/users/erase')) {
        return Promise.resolve({ id: 41, status: 'pending', bodies_deleted: 0, events_anonymized: 0, last_error: null })
      }
      if (path.endsWith('/app/users/erasures/41')) {
        polls += 1
        return Promise.resolve(polls < 2
          ? { id: 41, status: 'running', bodies_deleted: 1, events_anonymized: 0, last_error: null }
          : { id: 41, status: 'done', bodies_deleted: 3, events_anonymized: 1, last_error: null })
      }
      if (path.endsWith('/app-settings')) return Promise.resolve(base)
      return Promise.resolve({ keys: [] })
    })
    renderPage()
    const erase = await screen.findByRole('button', { name: 'Erase data' })
    expect(erase).toBeDisabled()
    fireEvent.change(screen.getByLabelText('User id'), { target: { value: ' user-9 ' } })
    fireEvent.click(erase)
    expect(privateRequest).not.toHaveBeenCalledWith('POST', expect.anything(), expect.anything())
    expect(await screen.findByRole('alertdialog')).toHaveTextContent('An install with the same ID loses its ID there too, so counts of affected installs can change. If an install has the same ID, enter it now: its error events cannot be found later. Without an install ID, screens, custom events, visits and profile stay.')
    fireEvent.click(await screen.findByRole('button', { name: 'Erase' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/sites/7/app/users/erase', { orgId: 3, body: { user_id: 'user-9' } }))
    expect(await screen.findByRole('status')).toHaveTextContent('Erasing in the background.')
    expect(screen.getByRole('button', { name: 'Erase data' })).toBeDisabled()
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('Erased 3 stored event bodies and anonymized 1 event.'), { timeout: 6000 })
    expect(privateRequest).toHaveBeenCalledWith('GET', '/api/private/sites/7/app/users/erasures/41', { orgId: 3 })
    expect(screen.getByRole('button', { name: 'Erase data' })).toBeEnabled()
  })

  it('reports a failed erasure', async () => {
    privateRequest.mockImplementation((method: string, path: string) => {
      if (method === 'POST' && path.endsWith('/app/users/erase')) {
        return Promise.resolve({ id: 42, status: 'failed', bodies_deleted: 0, events_anonymized: 0, last_error: 'boom' })
      }
      if (path.endsWith('/app-settings')) return Promise.resolve(base)
      return Promise.resolve({ keys: [] })
    })
    renderPage()
    fireEvent.change(await screen.findByLabelText('User id'), { target: { value: 'u' } })
    fireEvent.click(screen.getByRole('button', { name: 'Erase data' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Erase' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Erasure failed: boom')
  })

  it('sends both IDs and is done only when both erasures are', async () => {
    let polls = 0
    privateRequest.mockImplementation((method: string, path: string) => {
      if (method === 'POST' && path.endsWith('/app/users/erase')) {
        return Promise.resolve({ id: 42, status: 'done', bodies_deleted: 0, events_anonymized: 2, last_error: null, install_status_url: '/api/private/erasures/42' })
      }
      if (path.endsWith('/app/users/erasures/42')) {
        return Promise.resolve({ id: 42, status: 'done', bodies_deleted: 0, events_anonymized: 2, last_error: null })
      }
      if (path === '/api/private/erasures/42') {
        polls += 1
        return Promise.resolve({ id: 42, status: polls < 2 ? 'settling' : 'done', last_error: null })
      }
      if (path.endsWith('/app-settings')) return Promise.resolve(base)
      return Promise.resolve({ keys: [] })
    })
    renderPage()
    fireEvent.change(await screen.findByLabelText('User id'), { target: { value: 'u' } })
    fireEvent.change(screen.getByLabelText('Install ID'), { target: { value: ' install-1 ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Erase data' }))
    expect(await screen.findByRole('alertdialog')).toHaveTextContent("feedback and logs, the screens, custom events, visits and profile of the install, and the event bodies, attachments and feedback of the install's error events.")
    fireEvent.click(screen.getByRole('button', { name: 'Erase' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/sites/7/app/users/erase', { orgId: 3, body: { user_id: 'u', install_id: 'install-1' } }))
    expect(await screen.findByRole('status')).toHaveTextContent("Erasing the install's data in the background.")
    await waitFor(() => expect(polls).toBe(1))
    expect(screen.queryByText(/Erased/)).toBeNull()
    expect(screen.getByRole('button', { name: 'Erase data' })).toBeDisabled()
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent("Erased 0 stored event bodies and anonymized 2 events. Erased the install's data."), { timeout: 6000 })
    expect(screen.getByRole('button', { name: 'Erase data' })).toBeEnabled()
  })

  it('erases an install without a user and follows its own status', async () => {
    let polls = 0
    privateRequest.mockImplementation((method: string, path: string) => {
      if (method === 'POST' && path.endsWith('/app/users/erase')) {
        return Promise.resolve({ id: 41, status: 'pending', status_url: '/api/private/erasures/41', install_active_days_deleted: 2 })
      }
      if (path === '/api/private/erasures/41') {
        polls += 1
        return Promise.resolve({ id: 41, status: polls < 2 ? 'settling' : 'done', last_error: null })
      }
      if (path.endsWith('/app-settings')) return Promise.resolve(base)
      return Promise.resolve({ keys: [] })
    })
    renderPage()
    fireEvent.change(await screen.findByLabelText('Install ID'), { target: { value: ' install-1 ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Erase data' }))
    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveTextContent("Erase this install's data?")
    expect(dialog).toHaveTextContent("Without a user ID, logs and the user's ID on error events stay.")
    fireEvent.click(screen.getByRole('button', { name: 'Erase' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/sites/7/app/users/erase', { orgId: 3, body: { install_id: 'install-1' } }))
    expect(await screen.findByRole('status')).toHaveTextContent("Erasing the install's data in the background.")
    await waitFor(() => expect(polls).toBe(1))
    expect(screen.getByRole('button', { name: 'Erase data' })).toBeDisabled()
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent("Erased the install's data."), { timeout: 6000 })
    expect(screen.getByRole('button', { name: 'Erase data' })).toBeEnabled()
  })

  it('hides erasure from viewers', async () => {
    renderPage('viewer')
    await screen.findByLabelText('Tag allowlist')
    expect(screen.queryByRole('button', { name: 'Erase data' })).toBeNull()
  })

  it('has a title, and keeps the focus where the reader works', async () => {
    renderPage()
    expect(await screen.findByRole('heading', { level: 1, name: 'App' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Rotate key' }))
    expect(screen.getByText('The current key keeps working for 7 days.')).toHaveFocus()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.getByRole('button', { name: 'Rotate key' })).toHaveFocus()
    fireEvent.click(screen.getByRole('button', { name: 'Rotate key' }))
    fireEvent.click(screen.getByRole('button', { name: 'Rotate' }))
    await screen.findByDisplayValue('smk_new')
    fireEvent.click(screen.getAllByRole('button', { name: 'Close' }).at(-1)!)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Rotate key' })).toHaveFocus())
    fireEvent.change(screen.getByLabelText('User id'), { target: { value: 'user-9' } })
    fireEvent.click(screen.getByRole('button', { name: 'Erase data' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Erase' }))
    await waitFor(() => expect(screen.getByRole('heading', { level: 2, name: /Erase/ })).toHaveFocus())
  })

  it('creates the first key without speaking of a current one', async () => {
    const answer = privateRequest.getMockImplementation()!
    privateRequest.mockImplementation((method: string, path: string, options?: unknown) => path.endsWith('/ingest-keys') && method === 'GET' ? Promise.resolve({ keys: [] }) : answer(method, path, options))
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'Create key' }))
    expect(await screen.findByDisplayValue('smk_new')).toBeInTheDocument()
    expect(screen.queryByText(/keeps working/)).not.toBeInTheDocument()
  })

  it('lists keys and rotates after confirmation', async () => {
    renderPage()
    expect(await screen.findByText('smk_abcd1234…')).toBeInTheDocument()
    expect(screen.getByText(/The full key will appear automatically after your app sends its next report/)).toBeInTheDocument()
    expect(screen.getByText(/valid until/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Rotate key' }))
    expect(screen.getByText('The current key keeps working for 7 days.')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Rotate' }))
    expect(await screen.findByDisplayValue('smk_new')).toBeInTheDocument()
    expect(screen.getByText(/SUPERMETRY_APP_ID=pub7/)).toBeInTheDocument()
  })
})
