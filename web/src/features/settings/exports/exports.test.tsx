import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiProblem } from '@/lib/apiProblem'

import { uiSettings } from '@/messages/uiSettings'

import { privateRequest } from '../privateApi'
import { ExportsPage, isOverdue, scheduleChip } from './ExportsPage'
import { SettingsBundle } from './SettingsBundle'
import { draftOf, scheduleBody, type ExportSchedule } from './types'

vi.mock('@/lib/localTime', async (original) => ({ ...await original<typeof import('@/lib/localTime')>(), browserZone: () => 'Europe/Berlin' }))
vi.mock('../privateApi', async original => ({
  ...await original<typeof import('../privateApi')>(),
  privateRequest: vi.fn(),
}))
const request = vi.mocked(privateRequest)

beforeAll(() => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  HTMLElement.prototype.scrollIntoView = vi.fn()
  HTMLElement.prototype.hasPointerCapture = vi.fn(() => false)
})

const schedule: ExportSchedule = {
  id: 5, site_id: null, name: 'Nightly', frequency: 'daily', incremental: true, enabled: true,
  endpoint: 'https://s3.example.test', region: 'eu', bucket: 'stats', prefix: 'sm', access_key_id: 'AKIA', secret_set: true, path_style: false,
  next_run_at: '2026-11-19T03:00:00Z', last_run_at: '2026-11-18T03:00:00Z', last_status: 'failed', last_error: 'access denied',
}

function wrap(node: React.ReactNode) {
  return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>{node}</QueryClientProvider>)
}

beforeEach(() => {
  request.mockReset()
})
afterEach(cleanup)

describe('export schedule helpers', () => {
  it('maps status chips', () => {
    expect(scheduleChip({ enabled: true, last_status: 'succeeded' }).variant).toBe('success')
    expect(scheduleChip({ enabled: true, last_status: 'failed' }).variant).toBe('danger')
    expect(scheduleChip({ enabled: true, last_status: 'skipped' }).variant).toBe('warning')
    expect(scheduleChip({ enabled: false, last_status: 'succeeded' }).label).toBe('Paused')
    expect(scheduleChip({ enabled: true, last_status: null }).label).toBe('Not run yet')
  })

  it('calls a schedule overdue an hour after its next run', () => {
    const due = Date.parse(schedule.next_run_at)
    expect(isOverdue(schedule, due + 59 * 60_000)).toBe(false)
    expect(isOverdue(schedule, due + 61 * 60_000)).toBe(true)
    expect(isOverdue({ ...schedule, enabled: false }, due + 61 * 60_000)).toBe(false)
    expect(scheduleChip({ enabled: true, last_status: 'succeeded' }, true)).toEqual({ label: 'Overdue', variant: 'warning' })
    expect(scheduleChip({ enabled: true, last_status: null }, true).label).toBe('Overdue')
    expect(scheduleChip({ enabled: true, last_status: 'failed' }, true).label).toBe('Failed')
  })

  it('keeps the stored secret when the edit form leaves it empty', () => {
    const draft = draftOf(schedule)
    expect(draft.secret).toBe('')
    expect(scheduleBody(draft, 'edit')).not.toHaveProperty('secret')
    expect(scheduleBody({ ...draft, secret: 'new' }, 'edit')).toHaveProperty('secret', 'new')
    expect(scheduleBody(draft, 'edit')).not.toHaveProperty('site_id')
  })
})

describe('ExportsPage', () => {
  it('blocks non-managers', () => {
    wrap(<ExportsPage orgId={1} role="viewer" sites={[]} />)
    expect(screen.getByRole('alert')).toHaveTextContent('Only owners and admins can manage exports.')
    expect(request).not.toHaveBeenCalled()
  })

  it('lists schedules with chips and queues a run', async () => {
    request.mockImplementation(async (method, path) => {
      if (method === 'GET') return { schedules: [schedule] } as never
      return {} as never
    })
    wrap(<ExportsPage orgId={1} role="owner" sites={[]} />)
    const table = await screen.findByRole('table', { name: 'Scheduled exports' })
    expect(table).toHaveTextContent('Nightly')
    expect(table).toHaveTextContent('Failed')
    expect(table).toHaveTextContent('access denied')
    fireEvent.pointerDown(screen.getByRole('button', { name: 'Actions for Nightly' }), { button: 0, ctrlKey: false, pointerType: 'mouse' })
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Run now' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('POST', '/api/private/orgs/1/export-schedules/5/run', expect.anything()))
    expect(await screen.findByText('Export queued.')).toBeVisible()
  })

  // The password dialog opens from the menu item, which is gone by the time the dialog closes.
  it.each([['is cancelled', 'Cancel'], ['is given', 'Confirm']])('returns the focus to the menu button when the password for "Run now" %s', async (_case, button) => {
    let runs = 0
    request.mockImplementation(async (method, path) => {
      if (method === 'GET') return { schedules: [schedule] } as never
      if (path.endsWith('/run') && ++runs === 1) throw new ApiProblem(403, { code: 'reauth_required' })
      return {} as never
    })
    vi.stubGlobal('fetch', vi.fn(async () => new Response(null, { status: 204 })))
    wrap(<ExportsPage orgId={1} role="owner" sites={[]} />)
    const menu = await screen.findByRole('button', { name: 'Actions for Nightly' })
    menu.focus()
    fireEvent.keyDown(menu, { key: 'Enter' })
    const item = await screen.findByRole('menuitem', { name: 'Run now' })
    item.focus()
    fireEvent.click(item)
    fireEvent.change(await screen.findByLabelText('Password'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: button }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    if (button === 'Confirm') expect(await screen.findByText('Export queued.')).toBeVisible()
    await waitFor(() => expect(menu).toHaveFocus())
  })

  it.each([
    [10, 'Asia/Kolkata', /^Next run Nov 19, 2026, 8:30\sAM/, /^Nov 18, 2026, 8:30\sAM/],
    [11, 'Europe/Berlin', /^Next run Nov 19, 2026, 4:00\sAM/, /^Nov 18, 2026, 4:00\sAM/],
    [null, 'UTC', /^Next run Nov 19, 2026, 3:00\sAM/, /^Nov 18, 2026, 3:00\sAM/],
  ])('shows the runs of project %s in %s and names the zone if the browser has another one', async (site_id, zone, next, started) => {
    request.mockImplementation(async (_method, path) => (path.endsWith('/runs')
      ? { runs: [{ id: 1, status: 'succeeded', started_at: '2026-11-18T03:00:00Z', from_day: '2026-11-17', to_day: '2026-11-17', bytes: 10 }] }
      : { schedules: [{ ...schedule, site_id }] }) as never)
    wrap(<ExportsPage orgId={1} role="owner" sites={[{ id: 10, name: 'Shop', timezone: 'Asia/Kolkata' }, { id: 11, name: 'Docs', timezone: 'Europe/Berlin' }]} />)
    fireEvent.pointerDown(await screen.findByRole('button', { name: 'Actions for Nightly' }), { button: 0, ctrlKey: false, pointerType: 'mouse' })
    fireEvent.click(await screen.findByRole('menuitem', { name: uiSettings.exports.history }))
    const sheet = within(await screen.findByRole('dialog'))
    expect(await sheet.findByText(started)).toBeVisible()
    expect(sheet.getByText(next)).toBeVisible()
    expect(sheet.queryAllByText(/^Times in/).map((line) => line.textContent)).toEqual(zone === 'Europe/Berlin' ? [] : [`Times in ${zone}`])
  })

  it('shows since when an export is due', async () => {
    const at = (hours: number) => new Date(Date.now() + hours * 3_600_000).toISOString()
    const good = { ...schedule, last_status: 'succeeded' as const, last_error: '' }
    request.mockResolvedValue({ schedules: [
      { ...good, id: 1, name: 'Late', next_run_at: at(-5) },
      { ...good, id: 2, name: 'Fine', next_run_at: at(5) },
      { ...schedule, id: 3, name: 'Broken', next_run_at: at(-5) },
    ] } as never)
    wrap(<ExportsPage orgId={1} role="owner" sites={[]} />)
    const late = await screen.findByRole('row', { name: /Late/ })
    expect(late).toHaveTextContent('Overdue')
    expect(late).toHaveTextContent('Due: 5 hours ago. Not finished yet.')
    expect(late).not.toHaveTextContent('Succeeded')
    expect(screen.getByRole('row', { name: /Fine/ })).not.toHaveTextContent(/Overdue|Due:/)
    expect(screen.getByRole('row', { name: /Broken/ })).toHaveTextContent('Failedaccess deniedDue: 5 hours ago. Not finished yet.')
  })

  it('edit form never shows the secret, omits it when empty, and tests the connection', async () => {
    request.mockImplementation(async (method, path) => {
      if (method === 'GET') return { schedules: [schedule] } as never
      if (String(path).endsWith('/test')) return { ok: false, error: 'bad key' } as never
      return {} as never
    })
    wrap(<ExportsPage orgId={1} role="admin" sites={[]} />)
    await screen.findByRole('table')
    fireEvent.pointerDown(screen.getByRole('button', { name: 'Actions for Nightly' }), { button: 0, ctrlKey: false, pointerType: 'mouse' })
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Edit' }))
    const dialog = await screen.findByRole('dialog', { name: 'Edit scheduled export' })
    const secret = within(dialog).getByLabelText('Secret access key')
    expect(secret).toHaveValue('')
    expect(secret).toHaveAttribute('type', 'password')
    expect(dialog).toHaveTextContent('Stored. Leave empty to keep.')

    fireEvent.click(within(dialog).getByRole('button', { name: 'Test connection' }))
    expect(await within(dialog).findByText('Connection failed: bad key')).toBeVisible()

    fireEvent.click(within(dialog).getByRole('button', { name: 'Save schedule' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('PATCH', '/api/private/orgs/1/export-schedules/5', expect.objectContaining({ body: expect.not.objectContaining({ secret: expect.anything() }) })))
  })

  it('shows a failed test in the language of the user when the answer has a code', async () => {
    request.mockImplementation(async (method, path) => {
      if (method === 'GET') return { schedules: [schedule] } as never
      if (String(path).endsWith('/test')) return { ok: false, error: 'English text', code: 'export_storage_unreachable' } as never
      return {} as never
    })
    wrap(<ExportsPage orgId={1} role="admin" sites={[]} />)
    await screen.findByRole('table')
    fireEvent.pointerDown(screen.getByRole('button', { name: 'Actions for Nightly' }), { button: 0, ctrlKey: false, pointerType: 'mouse' })
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Edit' }))
    fireEvent.click(within(await screen.findByRole('dialog', { name: 'Edit scheduled export' })).getByRole('button', { name: 'Test connection' }))
    expect(await screen.findByText('Connection failed: The storage could not be reached. Check the endpoint, the region and the bucket. Private addresses only work if the server allows them.')).toBeVisible()
  })

  it('create form requires a secret and disables the connection test until saved', async () => {
    request.mockResolvedValue({ schedules: [] } as never)
    wrap(<ExportsPage orgId={1} role="owner" sites={[]} />)
    fireEvent.click(await screen.findByRole('button', { name: 'New schedule' }))
    const dialog = await screen.findByRole('dialog', { name: 'New scheduled export' })
    expect(within(dialog).getByRole('button', { name: 'Test connection' })).toBeDisabled()
    for (const [label, value] of [['Name', 'Weekly'], ['Region', 'eu'], ['Bucket', 'b'], ['Access key ID', 'AK']] as const) {
      fireEvent.change(within(dialog).getByLabelText(label), { target: { value } })
    }
    fireEvent.change(within(dialog).getByLabelText('Endpoint'), { target: { value: 'https://s3.example.test' } })
    fireEvent.submit(within(dialog).getByRole('button', { name: 'Save schedule' }).closest('form')!)
    expect(await within(dialog).findByText('Enter the secret access key')).toBeVisible()
    fireEvent.change(within(dialog).getByLabelText('Secret access key'), { target: { value: 's3cret' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save schedule' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('POST', '/api/private/orgs/1/export-schedules', expect.objectContaining({ body: expect.objectContaining({ secret: 's3cret', name: 'Weekly' }) })))
  })
})

describe('SettingsBundle', () => {
  const report = { dry_run: true, sites: [{ name: 'Docs', slug: 'docs', action: 'create', goals: 2 }], members: [{ email: 'a@example.test', role: 'viewer', action: 'would_invite' }], warnings: ['Share links are not recreated'] }

  it('links the download', () => {
    wrap(<SettingsBundle orgId={4} />)
    expect(screen.getByRole('link', { name: 'Download settings bundle' })).toHaveAttribute('href', '/api/private/orgs/4/settings-export')
  })

  it('resumes the bundle download after identity confirmation', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(Response.json({ code: 'reauth_required' }, { status: 403 }))
      .mockResolvedValueOnce(new Response(null, { status: 204 }))
      .mockResolvedValueOnce(new Response('{}', { headers: { 'Content-Disposition': 'attachment; filename="supermetry-settings-docs.json"' } }))
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    const url = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:bundle')
    try {
      wrap(<SettingsBundle orgId={4} />)
      fireEvent.click(screen.getByRole('link', { name: 'Download settings bundle' }))
      const dialog = await screen.findByRole('dialog', { name: 'Confirm it is you' })
      fireEvent.change(within(dialog).getByLabelText('Password'), { target: { value: 'pw' } })
      fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm' }))
      await waitFor(() => expect(click).toHaveBeenCalledTimes(1))
      expect(click.mock.contexts[0]).toHaveProperty('download', 'supermetry-settings-docs.json')
      expect(fetchMock.mock.calls[2]).toEqual(fetchMock.mock.calls[0])
    } finally {
      url.mockRestore()
      click.mockRestore()
      fetchMock.mockRestore()
    }
  })

  it('replaces the preview with actual project outcomes and warnings', async () => {
    request.mockResolvedValueOnce({ ...report, sites: [...report.sites, { name: 'Shop', action: 'create' }] }).mockResolvedValueOnce({
      dry_run: false, members: [{ email: 'a@example.test', role: 'viewer', action: 'listed_only' }], warnings: ['Refresh needed'],
      sites: [{ name: 'Docs', action: 'created' }, { name: 'Shop', action: 'failed', error: 'Project limit' }],
    })
    wrap(<SettingsBundle orgId={4} />)
    fireEvent.change(screen.getByLabelText('Import settings bundle'), { target: { files: [new File(['{}'], 'bundle.json')] } })
    fireEvent.click(await screen.findByRole('button', { name: 'Apply import' }))
    const result = await screen.findByRole('region', { name: 'Import finished.' })
    expect(result).toHaveTextContent(/Docs: created/i)
    expect(result).toHaveTextContent(/Shop: failed \(Project limit\)/i)
    expect(result).toHaveTextContent('a@example.test (viewer): listed only')
    expect(result).toHaveTextContent('Refresh needed')
    expect(screen.queryByRole('button', { name: 'Apply import' })).toBeNull()
  })

  it('runs a dry run first, then applies only after confirmation', async () => {
    request.mockResolvedValue(report as never)
    wrap(<SettingsBundle orgId={4} />)
    const file = new File([JSON.stringify({ version: 1 })], 'bundle.json', { type: 'application/json' })
    fireEvent.change(screen.getByLabelText('Import settings bundle'), { target: { files: [file] } })
    const region = await screen.findByRole('region', { name: 'What would change' })
    expect(region).toHaveTextContent('Docs: create, 2 goals')
    expect(region).toHaveTextContent('a@example.test')
    expect(region).toHaveTextContent('Share links are not recreated')
    expect(request).toHaveBeenCalledTimes(1)
    expect(request).toHaveBeenCalledWith('POST', '/api/private/orgs/4/settings-import?dry_run=true&invite_members=false', expect.objectContaining({ body: { version: 1 } }))

    fireEvent.click(screen.getByRole('checkbox', { name: /Invite bundle members/ }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('POST', '/api/private/orgs/4/settings-import?dry_run=true&invite_members=true', expect.anything()))
    fireEvent.click(await screen.findByRole('button', { name: 'Apply import' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('POST', '/api/private/orgs/4/settings-import?dry_run=false&invite_members=true', expect.anything()))
    expect(await screen.findByText('Import finished.')).toBeVisible()
  })

  it('rejects a file that is not JSON without calling the server', async () => {
    wrap(<SettingsBundle orgId={4} />)
    fireEvent.change(screen.getByLabelText('Import settings bundle'), { target: { files: [new File(['nope'], 'x.json')] } })
    expect(await screen.findByRole('alert')).toHaveTextContent('not a valid settings bundle')
    expect(request).not.toHaveBeenCalled()
  })
})
