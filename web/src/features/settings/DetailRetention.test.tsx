import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiProblem, apiProblem } from '@/lib/apiProblem'
import { useMe } from '@/lib/me'
import { TooltipProvider } from '@/components/ui/tooltip'

import { DetailRetentionSettings } from './DetailRetentionSettings'
import type { DetailRemovalStatus, RetentionSite } from './detailRemoval'
import { privateRequest } from './privateApi'
import { SiteGeneralPage } from './SettingsPages'

vi.mock('./privateApi', () => ({ privateRequest: vi.fn() }))
vi.mock('@tanstack/react-router', async (original) => ({ ...await original<typeof import('@tanstack/react-router')>(), useNavigate: () => vi.fn(), Link: ({ children }: { children: React.ReactNode }) => <a href="/">{children}</a> }))
vi.mock('@/lib/me', async (original) => ({ ...await original<typeof import('@/lib/me')>(), useMe: vi.fn() }))
const request = vi.mocked(privateRequest)
const patient = { timeout: 5_000 }

const site: RetentionSite & Record<string, unknown> = { id: 7, name: 'Shop', slug: 'shop', kind: 'web', public_id: 'pub', timezone: 'UTC', allowed_hosts: [], domains: [], profiles_enabled: false, retention_days: 90, detail_retention: 'totals' }
const nothing: DetailRemovalStatus = { reasons: [], days: { marked: 0, deleting: 0, finished: 0 }, kept_total: 0, kept: [], waiting_total: 0, waiting: [], came_back: [] }

/** The server: the site and the status, and what a PATCH answers. */
function serve(stored: object, status: object = {}, patch: (body: Record<string, unknown>) => unknown = (body) => ({ ...stored, ...body })) {
  request.mockImplementation(async (method, path, options) => {
    if (method === 'PATCH') return patch((options as { body: Record<string, unknown> }).body) as never
    if (path.endsWith('/detail-removal')) return { ...nothing, ...status } as never
    if (path.endsWith('/sites/7')) return stored as never
    return { data: [] } as never
  })
}
const refused = () => apiProblem(new Response(null, { status: 409 }), { code: 'detail_removal_confirmation_required', title: 'x' })
const patches = () => request.mock.calls.filter(([method]) => method === 'PATCH').map(([, , options]) => (options as { body: unknown }).body)
const wrap = (node: React.ReactNode) => render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}><TooltipProvider>{node}</TooltipProvider></QueryClientProvider>)
const show = (over: object = {}, status: object = {}, role: 'owner' | 'admin' | 'editor' | 'viewer' = 'owner') => {
  const shown = { ...site, ...over }
  serve(shown, status)
  return wrap(<DetailRetentionSettings site={shown} orgId={1} role={role} />)
}

beforeEach(() => { vi.mocked(useMe).mockReturnValue({ data: undefined } as never); vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ retention_forever: true, default_retention_days: 90 }), { status: 200 }))) })
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.clearAllMocks(); vi.unstubAllGlobals() })

function answerDuringFade(dialog: HTMLElement, confirm: HTMLElement) {
  dialog.querySelector<HTMLElement>('[data-slot="overlay-body"]')!.scrollTop = 300
  confirm.focus()
  fireEvent.click(confirm)
}

function simulateFade() {
  // Keep the closing dialog mounted until the server answers, as during the exit animation.
  const styles = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((element, pseudo) => {
    const style = styles(element, pseudo)
    if (element.matches('[role="alertdialog"]')) Object.defineProperty(style, 'animationName', { get: () => `fade-${element.getAttribute('data-state')}` })
    return style
  })
}

async function expectFreshQuestion(dialog: HTMLElement) {
  expect(dialog.querySelector('[data-slot="overlay-body"]')!.scrollTop).toBe(0)
  await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Cancel' })).toHaveFocus())
}

describe('the choice', { timeout: 20_000 }, () => {
  it('says what is lost before totals only is chosen, and sends the confirmation', async () => {
    show({ detail_retention: 'keep' })
    const save = screen.getByRole('button', { name: 'Save changes After the retention period' })
    expect(save).toBeDisabled()
    fireEvent.click(screen.getByRole('radio', { name: 'Keep totals only' }))
    fireEvent.click(save)
    const dialog = await screen.findByRole('alertdialog', { name: 'Keep totals only after 90 days?' }, patient)
    for (const text of [/events and recordings of these days are deleted for good/, /Single visits, visitor IDs and recordings cannot be exported/, /starts after 7 days\. Until then you can change it back\. After that only an earlier backup helps, and it has no recordings/, /up to about 10 days longer than the period/, /finished, even if you switch back/, /“Other” counts names of events, sources and campaigns that fewer than 5 visitors used/]) expect(dialog).toHaveTextContent(text)
    expect(patches()).toEqual([])
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument())
    expect(patches()).toEqual([])
    fireEvent.click(save)
    fireEvent.click(within(await screen.findByRole('alertdialog', undefined, patient)).getByRole('button', { name: 'Keep totals only' }))
    await waitFor(() => expect(patches()).toEqual([{ detail_retention: 'totals', confirm_detail_removal: true, seen_retention_days: 90 }]))
    await waitFor(() => expect(screen.getByRole('heading', { name: 'After the retention period' })).toHaveFocus())
  })

  it('names the period that the project has now when somebody has changed it meanwhile', async () => {
    simulateFade()
    const kept = { ...site, detail_retention: 'keep' }
    show({ detail_retention: 'keep' })
    serve({ ...kept, retention_days: 7 }, {}, (body) => {
      if (body.seen_retention_days !== 7) throw refused()
      return { ...site, retention_days: 7 }
    })
    fireEvent.click(screen.getByRole('radio', { name: 'Keep totals only' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save changes After the retention period' }))
    const first = await screen.findByRole('alertdialog', { name: 'Keep totals only after 90 days?' }, patient)
    answerDuringFade(first, within(first).getByRole('button', { name: 'Keep totals only' }))
    const again = await screen.findByRole('alertdialog', { name: 'Keep totals only after 7 days?' }, patient)
    await expectFreshQuestion(again)
    expect(again).toHaveTextContent('This project was changed meanwhile. Its retention period now: 7 days.')
    expect(again).toHaveTextContent('work only for the last 7 days')
    expect(patches()).toHaveLength(1)
    fireEvent.click(within(again).getByRole('button', { name: 'Keep totals only' }))
    await waitFor(() => expect(patches()).toEqual([90, 7].map((seen_retention_days) => ({ detail_retention: 'totals', confirm_detail_removal: true, seen_retention_days }))), patient)
    await waitFor(() => expect(screen.queryByText(/changed meanwhile/)).not.toBeInTheDocument())
  })

  it.each([['has totals only by then', () => site], ['cannot be read again', () => { throw new Error('down') }]] as const)('does not ask again when the project %s', async (name, read) => {
    show({ detail_retention: 'keep' })
    request.mockImplementation(async (method, path) => {
      if (method === 'PATCH') throw refused()
      if (path.endsWith('/sites/7')) return read() as never
      return nothing as never
    })
    fireEvent.click(screen.getByRole('radio', { name: 'Keep totals only' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save changes After the retention period' }))
    fireEvent.click(within(await screen.findByRole('alertdialog', undefined, patient)).getByRole('button', { name: 'Keep totals only' }))
    expect(await screen.findByRole('alert', undefined, patient)).toHaveTextContent(name.startsWith('has') ? 'changed meanwhile' : 'has to be confirmed')
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(patches()).toHaveLength(1)
  })

  it('shows the changed period without asking to save when totals only is already selected', async () => {
    serve({ ...site, detail_retention: 'keep' })
    wrap(<SiteGeneralPage orgId={1} siteId={7} role="owner" />)
    fireEvent.click(await screen.findByRole('radio', { name: 'Keep totals only' }, patient))
    const save = screen.getByRole('button', { name: 'Save changes After the retention period' })
    fireEvent.click(save)
    const dialog = await screen.findByRole('alertdialog', { name: 'Keep totals only after 90 days?' }, patient)
    serve({ ...site, retention_days: 7 }, {}, () => { throw refused() })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Keep totals only' }))
    const alert = await screen.findByRole('alert', undefined, patient)
    expect(alert).toHaveTextContent('Its retention period now: 7 days.')
    expect(alert).not.toHaveTextContent('Please check this before you save')
    expect(screen.getByRole('radio', { name: 'Keep totals only' })).toBeChecked()
    expect(save).toBeDisabled()
  })

  it('switches back without a question, after signing in again where the server wants it', async () => {
    let denied = true
    show()
    serve(site, {}, (body) => {
      if (denied) { denied = false; throw new ApiProblem(403, { code: 'reauth_required', title: 'Reauthentication required' }) }
      return { ...site, ...body }
    })
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: true, status: 204 }))
    fireEvent.click(screen.getByRole('radio', { name: 'Keep totals and visit details' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save changes After the retention period' }))
    const reauth = await screen.findByRole('dialog', { name: 'Confirm it is you' }, patient)
    fireEvent.change(within(reauth).getByLabelText('Password'), { target: { value: 'pw' } })
    fireEvent.click(within(reauth).getByRole('button', { name: 'Confirm' }))
    await waitFor(() => expect(patches()).toEqual([{ detail_retention: 'keep' }, { detail_retention: 'keep' }]), patient)
  })

  it('shows no failure when somebody does not sign in again, and shows others', async () => {
    show()
    serve(site, {}, () => { throw new ApiProblem(403, { code: 'reauth_required', title: 'Reauthentication required' }) })
    fireEvent.click(screen.getByRole('radio', { name: 'Keep totals and visit details' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save changes After the retention period' }))
    fireEvent.click(within(await screen.findByRole('dialog', undefined, patient)).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Save changes After the retention period' })).toBeEnabled())
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    serve(site, {}, () => { throw apiProblem(new Response(null, { status: 403 }), { code: 'detail_retention_owner_only', title: 'x' }) })
    fireEvent.click(screen.getByRole('button', { name: 'Save changes After the retention period' }))
    expect(await screen.findByRole('alert', undefined, patient)).toHaveTextContent('Only owners and admins can change what is kept')
    serve(site, {}, () => { throw apiProblem(new Response(null, { status: 403 }), { code: 'not_while_impersonating', title: 'x' }) })
    fireEvent.click(screen.getByRole('button', { name: 'Save changes After the retention period' }))
    expect(await screen.findByText('This is not possible while you are signed in as another user.', undefined, patient)).toBeVisible()
  })

  it('does not ask an administrator who is signed in as this person for a password', async () => {
    show()
    request.mockImplementation(async (method, path) => {
      if (method === 'PATCH') throw new ApiProblem(403, { code: 'reauth_required', title: 'x' })
      return (path.endsWith('/detail-removal') ? nothing : { data: [] }) as never
    })
    vi.mocked(useMe).mockReturnValue({ data: { user: {}, impersonated_by_email: 'root@example.test' } } as never)
    cleanup()
    wrap(<DetailRetentionSettings site={site} orgId={1} role="owner" />)
    fireEvent.click(screen.getByRole('radio', { name: 'Keep totals and visit details' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save changes After the retention period' }))
    expect(await screen.findByRole('alert', undefined, patient)).toHaveTextContent('This support session is older than 10 minutes.')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(patches()).toHaveLength(1)
  })

  it.each(['editor', 'viewer'] as const)('shows the state to a person with the role %s, who cannot change it', async (role) => {
    show({}, {}, role)
    expect(screen.getByRole('radio', { name: 'Keep totals only' })).toBeChecked()
    for (const radio of screen.getAllByRole('radio')) expect(radio).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Save changes After the retention period' })).not.toBeInTheDocument()
    expect(screen.getByText(/only owners and admins can change this/i)).toBeVisible()
    expect(await screen.findByText('Details of older days are deleted automatically')).toBeVisible()
  })

  it('does not promise deletion for a project without a period, for a demo, or when the setting is unknown', async () => {
    show({ retention_days: 0 })
    expect(screen.getByText(/keeps everything for ever/)).toBeVisible()
    await waitFor(() => expect(request).toHaveBeenCalled())
    expect(screen.queryByText(/deleted automatically/)).not.toBeInTheDocument()
    cleanup()
    show({ is_demo: true })
    expect(screen.getByText('Demo projects always keep everything.')).toBeVisible()
    expect(screen.queryByRole('radio')).not.toBeInTheDocument()
    cleanup()
    show({ detail_retention: undefined })
    expect(screen.getByText(/could not read this setting/)).toBeVisible()
    for (const radio of screen.getAllByRole('radio')) expect(radio).not.toBeChecked()
  })
})

describe('the state of the deletion', { timeout: 20_000 }, () => {
  it.each([
    ['older_server', /An older server, or another program/],
    ['servers_unknown', /connection pooler such as PgBouncer/],
    ['restored', /restored from a backup or copied/],
    ['paused', /Somebody has paused the deletion/],
    ['waits_again', /Then everything waits for 7 days/],
    ['not_running', /has not run for more than 3 hours/],
    ['many_days_differ', /no more days are marked for deletion/],
  ])('says plainly that nothing is deleted: %s', async (reason, text) => {
    show({}, { reasons: [reason] })
    expect(await screen.findByText('No details are being deleted now')).toBeVisible()
    expect(screen.getByText(text)).toBeVisible()
    expect(screen.queryByText('Details of older days are deleted automatically')).not.toBeInTheDocument()
  })

  it('says that everything waits again when the check has not run for a day', async () => {
    show({}, { reasons: ['not_running'], last_run_at: new Date(Date.now() - 5 * 3_600_000).toISOString() })
    expect(await screen.findByText(/has not run for more than 3 hours/)).not.toHaveTextContent('7 more days')
    cleanup()
    show({}, { reasons: ['not_running'], last_run_at: new Date(Date.now() - 25 * 3_600_000).toISOString() })
    expect(await screen.findByText(/has not run for more than 3 hours/)).toHaveTextContent('everything waits for 7 more days')
  })

  it('says that no more days are marked while three differ, and that marked ones still go', async () => {
    show({}, { reasons: ['totals_differ', 'many_days_differ'], days: { marked: 2, deleting: 0, finished: 0 } })
    expect(await screen.findByText(/Somebody has to decide about these days first/)).toBeVisible()
    expect(screen.getByText('Some days keep their details for now')).toBeVisible()
    expect(screen.queryByText(/because events arrived late/)).not.toBeInTheDocument()
  })

  it.each([
    [{ can_count: true }, 'Late events can still be counted, with'],
    [{ can_count: true, count_until: '2999-01-01T00:00:00Z' }, 'Late events can be counted until'],
    [{ can_count: true, count_until: '2020-01-01T00:00:00Z' }, 'can still be counted until the deletion of a day beside this one begins'],
    [{ can_count: false }, 'Late events can no longer be counted'],
  ])('says whether late events can be counted: %j', async (day, text) => {
    show({}, { reasons: ['totals_differ'], kept_total: 1, kept: [{ day: '2026-01-02', reason: 'totals_differ', late_events: true, accepted: false, ...day }] })
    expect((await screen.findByText('Days that keep their details: 1')).closest('details')).toHaveTextContent(text)
  })

  it('says until when the choice can be changed back, and no next deletion', async () => {
    show({ detail_removal_starts_at: new Date(Date.now() + 5 * 86_400_000).toISOString() }, { next_deletion_at: '2026-01-05T04:00:00Z' })
    expect(await screen.findByText(/changed less than 7 days ago/)).toBeVisible()
    expect(screen.getByText('No details are being deleted now')).toBeVisible()
    expect(screen.queryByText('Next deletion')).not.toBeInTheDocument()
  })

  it('says that only some days wait, and lists them', async () => {
    show({}, {
      reasons: ['totals_differ', 'day_waits'], days: { marked: 3, deleting: 1, finished: 12 },
      kept_total: 60, kept: [{ day: '2026-01-02', reason: 'totals_differ', late_events: true, can_count: false, accepted: false }],
      waiting_total: 1, waiting: [{ day: '2026-01-03', since: '2026-02-01T10:00:00Z' }],
      came_back: [{ day: '2026-01-04', rows: 5, at: '2026-02-02T10:00:00Z' }],
    })
    expect(await screen.findByText('Some days keep their details for now')).toBeVisible()
    const kept = screen.getByText('Days that keep their details: 60').closest('details')!
    expect(kept).toHaveTextContent(/Late events can no longer be counted/)
    expect(kept).toHaveTextContent('Not shown: 59')
    expect(screen.getByText('Days that must be counted again first: 1').closest('details')).toHaveTextContent(/Waiting since/)
    expect(screen.getByText('Late data that was deleted again: 1').closest('details')).toHaveTextContent(/Rows: 5/)
  })

  it('names connections only when the server sends them, and says otherwise who can help', async () => {
    show({}, { reasons: ['older_server'], server: { older_connections: ['old-app', ''], older_seen_at: '2026-02-02T10:00:00Z' } })
    expect(await screen.findByText(/old-app, a connection without a name/)).toBeVisible()
    expect(screen.queryByText('Whoever runs the server can solve this.')).not.toBeInTheDocument()
    cleanup()
    show({}, { reasons: ['older_server'] })
    expect(await screen.findByText('Whoever runs the server can solve this.')).toBeVisible()
    expect(screen.getByText('supermetry detail-removal status 7')).toBeVisible()
  })

  it.each([['project', 'supermetry detail-removal continue 7'], ['all', 'supermetry detail-removal continue']])('gives the command that ends a pause of: %s', async (paused_for, command) => {
    show({}, { reasons: ['paused'], paused_for })
    expect(await screen.findByText(command)).toBeVisible()
  })

  it('shows a reason that it does not know as an error, with its code', async () => {
    show({}, { reasons: ['moon_phase'] })
    expect(await screen.findByText('moon_phase')).toBeVisible()
    expect(screen.getByText('No details are being deleted now')).toBeVisible()
  })

  it('shows pending recording copies even after the day is finished', async () => {
    const days = { marked: 0, deleting: 0, finished: 1 }
    show({}, { days, recording_deletions_pending: true })
    expect(await screen.findByText(/Some recording copies still await deletion/)).toBeVisible()
    cleanup()
    show({}, { days })
    expect(await screen.findByText('Days with totals only')).toBeVisible()
    expect(screen.queryByText(/Some recording copies/)).not.toBeInTheDocument()
  })

  it('shows what is left after switching back, and nothing for a project that never deleted', async () => {
    show({ detail_retention: 'keep', detail_available_from: '2026-01-10' }, { days: { marked: 0, deleting: 0, finished: 4 } })
    expect(await screen.findByText('Details available from')).toBeVisible()
    expect(screen.queryByText(/deleted automatically|being deleted now/)).not.toBeInTheDocument()
    cleanup()
    show({ detail_retention: 'keep' })
    await waitFor(() => expect(request).toHaveBeenCalled())
    expect(screen.queryByText('Last check')).not.toBeInTheDocument()
  })

  it('does not say that all is well when the state cannot be loaded', async () => {
    request.mockRejectedValue(new Error('down'))
    wrap(<DetailRetentionSettings site={site} orgId={1} role="owner" />)
    expect(await screen.findByText('Whether details are being deleted could not be loaded.')).toBeVisible()
    expect(screen.queryByText(/deleted automatically/)).not.toBeInTheDocument()
  })
})

describe('a shorter period', { timeout: 20_000 }, () => {
  const page = (role: 'owner' | 'editor' = 'owner') => wrap(<SiteGeneralPage orgId={1} siteId={7} role={role} />)
  const shorten = async () => {
    const period = await waitFor(() => { const found = document.querySelector<HTMLSelectElement>('#site-retention'); if (!found) throw new Error('not loaded'); return found }, patient)
    await waitFor(() => expect(period).toHaveTextContent('30'))
    fireEvent.change(period, { target: { value: '30' } })
    fireEvent.submit(period.closest('form')!)
  }

  it('says what is deleted while the project keeps totals only, and confirms it', async () => {
    serve(site)
    page()
    await shorten()
    const dialog = await screen.findByRole('alertdialog', undefined, patient)
    expect(dialog).toHaveTextContent('also deletes the details of all days older than 30 days')
    fireEvent.click(within(dialog).getAllByRole('button').at(-1)!)
    await waitFor(() => expect(patches()).toEqual([expect.objectContaining({ retention_days: 30, confirm_detail_removal: true, seen_retention_days: 90 })]))
  })

  const answer = async () => fireEvent.click(within(await screen.findByRole('alertdialog', undefined, patient)).getAllByRole('button').at(-1)!)

  it.each([
    ['chosen totals only', { ...site, detail_retention: 'keep' }, { ...site }, undefined, 90],
    ['made the period longer', site, { ...site, retention_days: 365 }, 90, 365],
  ])('asks again when somebody else has %s meanwhile', async (_, before, after, first, second) => {
    simulateFade()
    let stored: object = before
    request.mockImplementation(async (method, path, options) => {
      if (path.endsWith('/detail-removal')) return nothing as never
      if (method !== 'PATCH') return (path.endsWith('/sites/7') ? stored : { data: [] }) as never
      stored = after
      const { body } = options as { body: Record<string, unknown> }
      if (body.seen_retention_days !== second) throw refused()
      return { ...site, retention_days: 30 } as never
    })
    page()
    await shorten()
    const dialog = await screen.findByRole('alertdialog', undefined, patient)
    answerDuringFade(dialog, within(dialog).getAllByRole('button').at(-1)!)
    await waitFor(() => expect(screen.getByRole('alertdialog')).toHaveTextContent(`Its retention period now: ${second === 365 ? 365 : 90} days`), patient)
    await expectFreshQuestion(screen.getByRole('alertdialog'))
    expect(screen.getByRole('alertdialog')).toHaveTextContent('also deletes the details of all days older than 30 days')
    expect(patches()).toHaveLength(1)
    await answer()
    await waitFor(() => expect(patches()).toHaveLength(2), patient)
    expect((patches() as Record<string, unknown>[]).map((body) => body.seen_retention_days)).toEqual([first, second])
    expect(patches()[1]).toMatchObject({ retention_days: 30, confirm_detail_removal: true })
  })

  it('does not ask again when the period is no longer a shorter one', async () => {
    let days = 90
    request.mockImplementation(async (method, path) => {
      if (method === 'PATCH') { days = 7; throw refused() }
      if (path.endsWith('/detail-removal')) return nothing as never
      return (path.endsWith('/sites/7') ? { ...site, retention_days: days } : { data: [] }) as never
    })
    page()
    await shorten()
    await answer()
    expect(await screen.findByText(/changed meanwhile. Its retention period now: 7 days/, undefined, patient)).toBeVisible()
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  })

  it('does not offer it to editors', async () => {
    serve(site)
    page('editor')
    expect(await screen.findByText(/only owners and admins can shorten this period/, undefined, patient)).toBeVisible()
    const period = document.querySelector<HTMLSelectElement>('#site-retention')!
    await waitFor(() => expect(within(period).getByRole('option', { name: /30/ })).toBeDisabled())
    expect(within(period).getByRole('option', { name: /365|1 year/ })).toBeEnabled()
  })
})
