import '@testing-library/jest-dom/vitest'

import { act, cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', async (original) => ({ ...await original<typeof import('@/features/settings/privateApi')>(), privateRequest }))
vi.mock('@tanstack/react-router', async (original) => ({
  ...await original<typeof import('@tanstack/react-router')>(),
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
}))

import { AdminAuditPage } from '@/features/admin/AdminAuditPage'
import { AdminOrganizationsPage } from '@/features/admin/AdminOrganizationsPage'
import { AdminSitesPage } from '@/features/admin/AdminSitesPage'
import { AdminUsersPage } from '@/features/admin/AdminUsersPage'
import { IssueActivity } from '@/features/apps/IssueActivity'
import { IssueFeedback } from '@/features/apps/IssueFeedback'
import { renderWithQuery } from '@/features/apps/testing'
import { StarsEvents } from '@/features/github-stars/StarsEvents'
import { StarsOrgProvider } from '@/features/github-stars/starsOrg'
import { LogSearch } from '@/features/obs/logs/LogSearch'

const at = '2026-10-12T10:00:00Z'
const storage = { estimated_storage_bytes: 1, database_bytes: 1, replay_bytes: 0, measured_at: at, measurement_version: 1 }
const byCursor = (row: (name: string) => object) => (names: string[], more: boolean) => ({ data: names.map(row), next_cursor: more ? 'next' : null })

type List = {
  name: string
  node: ReactNode
  /** The address of its requests. */
  path: RegExp
  button: string
  loading: string
  /** The answer with these rows. `more` says that another page follows. */
  page: (names: string[], more: boolean) => object
  /** Rows of a full page, where the server does not say itself that more follow. */
  size?: number
}

const lists: List[] = [
  { name: 'users', node: <AdminUsersPage currentUserId={0} />, path: /\/admin\/users/, button: 'Load more', loading: 'Loading…',
    page: byCursor((name) => ({ id: Number(name.slice(4)), email: 'a@example.test', name, instance_admin: false, disabled: false, password_reset_required: false, totp_enabled: false, created_at: at, memberships: [] })) },
  { name: 'projects', node: <AdminSitesPage />, path: /\/admin\/sites/, button: 'Load more', loading: 'Loading…',
    page: byCursor((name) => ({ id: Number(name.slice(4)), name, public_id: 'p', organization: 'Org', pageviews: 1, storage, last_event_at: at, retention_days: 365 })) },
  { name: 'organizations', node: <AdminOrganizationsPage />, path: /\/admin\/organizations/, button: 'Load more', loading: 'Loading…',
    page: byCursor((name) => ({ id: Number(name.slice(4)), name, slug: 's', member_count: 1, site_count: 1, site_limit: 10, storage })) },
  { name: 'audit log', node: <AdminAuditPage />, path: /\/admin\/audit/, button: 'Load more', loading: 'Loading…',
    page: byCursor((name) => ({ id: Number(name.slice(4)), action: name, target_type: 'site', target_id: 1, metadata: {}, created_at: at })) },
  { name: 'stars', node: <StarsOrgProvider value={{ orgId: 1, canManage: true }}><StarsEvents repoId={1} timeZone="UTC" /></StarsOrgProvider>, path: /\/events\?/, button: 'Load more', loading: 'Loading…',
    page: byCursor((name) => ({ id: Number(name.slice(4)), user_id: 1, login: name, action: 'starred', occurred_at: at, source: 'webhook' })) },
  { name: 'logs', node: <LogSearch org="acme" site="desk" siteId={7} timezone="UTC" />, path: /\/obs\/logs/, button: 'Load more', loading: 'Loading…',
    page: byCursor((name) => ({ ts: at, severity: 9, severity_text: 'info', service: 'api', environment: '', release: '', body: name, truncated: false, attributes: {} })) },
  { name: 'issue activity', node: <IssueActivity siteId={7} timezone="UTC" issueId={11} />, path: /\/activity/, button: 'Load older activity', loading: 'Loading activity…', size: 50,
    page: (names) => ({ activity: names.map((name) => ({ id: Number(name.slice(4)), at, kind: 'commented', actor_name: name, data: {} })) }) },
  { name: 'issue feedback', node: <IssueFeedback siteId={7} timezone="UTC" issueId={11} />, path: /\/feedback/, button: 'Load older feedback', loading: 'Loading feedback…', size: 20,
    page: (names, more) => ({ feedback: [...names, ...(more ? ['Row 999'] : [])].map((name) => ({ id: Number(name.slice(4)), at, issue_id: null, issue_title: null, event_id: null, name: null, has_contact: false, message: name, url: null, release: null, environment: null })) }) },
]

/** Rows of a page, `Row <from>` and up. */
const rows = (list: List, from: number) => Array.from({ length: list.size ?? 2 }, (_, i) => `Row ${from + i}`)
const row = (name: string) => screen.getByText(name).closest('li, tr')

/** Answers the requests of the list in turn; the last one stays open until the test settles it. */
let answers: (() => Promise<unknown>)[]
const asked = vi.fn()
function open(list: List, ...next: (() => Promise<unknown>)[]) {
  answers = [async () => list.page(rows(list, 100), true), ...next]
  privateRequest.mockImplementation((_method: string, path: string) => {
    if (!list.path.test(path)) return new Promise(() => {})
    asked()
    return answers.shift()!()
  })
  renderWithQuery(list.node)
}
async function press(list: List) {
  const button = await screen.findByRole('button', { name: list.button })
  button.focus()
  fireEvent.click(button)
  return button
}

beforeEach(() => { privateRequest.mockReset(); asked.mockReset() })
afterEach(cleanup)

describe.each(lists)('Loading more of the list: $name', (list) => {
  it('moves the focus to the first new row, on a middle page and on the last one', async () => {
    open(list, async () => list.page(rows(list, 200), true), async () => list.page(['Row 300'], false))
    await press(list)
    await waitFor(() => expect(row('Row 200')).toHaveFocus())
    await press(list)
    await waitFor(() => expect(row('Row 300')).toHaveFocus())
    expect(screen.queryByRole('button', { name: list.button })).toBeNull()
  })

  it('moves the focus to the last row when nothing more is left', async () => {
    open(list, async () => list.page([], false))
    await press(list)
    await waitFor(() => expect(row(rows(list, 100).at(-1)!)).toHaveFocus())
  })

  it('keeps the focus on the button while loading and after an error, which shows next to it', async () => {
    let fail!: (error: Error) => void
    open(list, () => new Promise((_, no) => { fail = no }))
    const button = await press(list)
    await waitFor(() => expect(button).toHaveAttribute('aria-disabled', 'true'))
    expect(button).toHaveTextContent(list.loading)
    fireEvent.click(button)
    expect(asked).toHaveBeenCalledTimes(2)
    expect(button).toHaveFocus()
    await act(async () => fail(new Error('no connection')))
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('no connection')
    expect(alert.parentElement).toContainElement(button)
    expect(button).toHaveFocus()
    expect(button).toHaveAttribute('aria-disabled', 'false')
  })
})

describe('A person who moves on while a page loads', () => {
  const list = lists.find(({ name }) => name === 'projects')!
  /** Presses the button; the function returned lets the page arrive, with another one after it. */
  async function loading() {
    let arrive!: (page: object) => void
    open(list, () => new Promise((ok) => { arrive = ok }))
    const button = await press(list)
    await waitFor(() => expect(button).toHaveAttribute('aria-disabled', 'true'))
    return { button, arrive: async () => {
      await act(async () => arrive(list.page(['Row 200'], true)))
      await screen.findByText('Row 200')
      await waitFor(() => expect(button).toHaveAttribute('aria-disabled', 'false'))
    } }
  }

  it('keeps the details of a row open and focused', async () => {
    const { arrive } = await loading()
    const details = screen.getAllByRole('button', { name: /storage/i, expanded: false })[0]!
    details.focus()
    fireEvent.click(details)
    const popover = await screen.findByRole('dialog')
    await waitFor(() => expect(popover).toHaveFocus())
    await arrive()
    expect(screen.getByRole('dialog')).toHaveFocus()
  })

  it('stays where it is after a click beside the button', async () => {
    const { button, arrive } = await loading()
    act(() => button.blur())
    await arrive()
    expect(button).toBeInTheDocument()
    expect(document.body).toHaveFocus()
  })
})
