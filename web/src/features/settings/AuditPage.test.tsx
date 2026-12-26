import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

const entry = { target_type: 'site', target_id: 7, created_at: '2026-10-12T08:00:00Z' }
const answer = vi.hoisted(() => ({ data: [] as object[] }))
const members = vi.hoisted(() => vi.fn())
vi.mock('./privateApi', async (original) => ({
  ...await original<typeof import('./privateApi')>(),
  privateRequest: async (_: string, path: string) => (path.endsWith('/members') ? members() : answer),
}))

import { AuditPage } from './SettingsPages'

afterEach(() => { cleanup(); vi.clearAllMocks() })

const show = () => render(<QueryClientProvider client={new QueryClient()}><AuditPage orgId={1} orgName="Acme" sites={[{ id: 7, name: "Shop" }]} /></QueryClientProvider>)

it('shows the old and the new value of each changed setting', async () => {
  answer.data = [
    { ...entry, id: 3, action: 'site.replay_settings_changed', metadata: { changes: [
      { setting: 'mask', old: false, new: true },
      { setting: 'triggers.url_patterns', old: [], new: ['/shop/*'] },
    ] } },
    { ...entry, id: 2, action: 'site.updated', metadata: { fields: 1 } },
    { ...entry, id: 1, action: 'site.deleted', metadata: null },
  ]
  show()
  expect(await screen.findByText('mask: false → true')).toBeVisible()
  expect(screen.getByText('triggers.url_patterns: [] → ["/shop/*"]')).toBeVisible()
  expect(screen.getAllByText(/→/)).toHaveLength(2)
  expect(screen.getByText('site.updated')).toBeVisible()
  expect(screen.getByText('site.deleted')).toBeVisible()
})

it('shows who caused an entry', async () => {
  const by = (id: number, kind: string, more: object = {}, metadata: object = {}) => ({ ...entry, id, action: `action.${id}`, actor_user_id: 10 + id, actor: { kind, ...more }, metadata })
  answer.data = [
    by(1, 'user', { name: 'Ann', email: 'ann@example.test' }),
    by(2, 'user', { name: '', email: 'bob@example.test' }, { impersonated_by: 1 }),
    by(3, 'not_member'),
    by(4, 'deleted_user'),
    by(5, 'api_key', { name: 'Reporting', prefix: 'abcd1234' }),
    by(6, 'admin_api_key'),
    by(7, 'system'),
    by(8, 'system_or_deleted_api_key'),
    by(9, 'unknown'),
  ]
  show()
  await screen.findByText('action.1')
  expect(screen.getByRole('columnheader', { name: 'User' })).toBeVisible()
  const who = screen.getAllByRole('row').slice(1).map((row) => row.querySelectorAll('td')[1]!.innerText ?? row.querySelectorAll('td')[1]!.textContent)
  expect(who).toEqual([
    'Annann@example.test',
    'bob@example.testAn administrator of this server was signed in as this user',
    'User 13, not a member of this organization',
    'Deleted user 14',
    'ReportingAPI key abcd1234',
    'API key of the server administration',
    'System',
    'System or a deleted API key',
    'Unknown person',
  ])
})

it('shows entries whose changes have another form', async () => {
  answer.data = [null, 'text', 7, { setting: 'mask' }, [null, 3, {}, { setting: 'mask', old: false, new: true }, { setting: 'consent' }]]
    .map((changes, i) => ({ ...entry, id: i + 1, action: `action.${i + 1}`, metadata: { changes } }))
  show()
  expect(await screen.findByText('mask: false → true')).toBeVisible()
  expect(screen.getByText('consent: – → –')).toBeVisible()
  expect(screen.getAllByText(/→/)).toHaveLength(2)
  for (let i = 1; i <= 5; i++) expect(screen.getByText(`action.${i}`)).toBeVisible()
})

it('shortens long values, says so and opens them on demand', async () => {
  const patterns = Array.from({ length: 900 }, (_, i) => `/shop/${i}`)
  const text = 'x'.repeat(500)
  answer.data = [{ ...entry, id: 1, action: 'site.replay_settings_changed', metadata: { changes: [
    { setting: 'patterns', old: patterns.slice(0, 3), new: patterns },
    { setting: 'text', old: 'short', new: text },
    { setting: 'mask', old: false, new: true },
  ] } }]
  show()
  expect(await screen.findByText('patterns: ["/shop/0","/shop/1","/shop/2"] → ["/shop/0","/shop/1","/shop/2", … 897 more]')).toBeVisible()
  expect(screen.getByText(`text: "short" → "${'x'.repeat(119)}…`)).toBeVisible()
  expect(screen.getAllByRole('button')).toHaveLength(2)
  fireEvent.click(screen.getByRole('button', { name: 'Show all of patterns' }))
  expect(screen.getByText(`patterns: ["/shop/0","/shop/1","/shop/2"] → ${JSON.stringify(patterns)}`)).toBeVisible()
  fireEvent.click(screen.getByRole('button', { name: 'Show all of text' }))
  expect(screen.getByText(`text: "short" → "${text}"`)).toBeVisible()
  fireEvent.click(screen.getByRole('button', { name: 'Show less of patterns' }))
  expect(screen.getByText(/897 more/)).toBeVisible()
})

it('shows what an entry is about, by its name if it is known', async () => {
  members.mockResolvedValue({ data: [{ user_id: 4, name: 'Ann', email: 'ann@example.test' }, { user_id: 5, name: '', email: 'bob@example.test' }] })
  const about = (id: number, target_type: string, target_id: number, metadata: object | null = null) => ({ ...entry, id, action: `action.${id}`, target_type, target_id, metadata })
  answer.data = [
    about(1, 'site', 7), about(2, 'site', 8), about(3, 'site', 9, { name: 'Old shop' }),
    about(4, 'organization', 1), about(5, 'membership', 4), about(6, 'user', 5), about(7, 'membership', 6),
    about(8, 'link', 12, { site_id: 7, slug: 'promo' }), about(9, 'goal', 3, { site_id: 7 }), about(10, 'goal', 3, { site_id: 8 }),
    about(11, 'api_key', 2, { name: 'Reporting' }), about(12, 'invitation', 2, { email: 'new@example.test', role: 'viewer' }),
    about(13, 'link', 13, { slug: { any: 'form' }, site_id: '7' }),
  ]
  show()
  await screen.findByText('Ann')
  const targets = screen.getAllByRole('row').slice(1).map((row) => [...row.querySelectorAll('td')[3]!.querySelectorAll('p')].map((line) => line.textContent))
  expect(targets).toEqual([
    ['Shop', 'site 7'], ['site 8'], ['Old shop', 'site 9'],
    ['Acme', 'organization 1'], ['Ann', 'membership 4'], ['bob@example.test', 'user 5'], ['membership 6'],
    ['promo', 'link 12 · Shop'], ['goal 3', 'Shop'], ['goal 3'],
    ['Reporting', 'api_key 2'], ['invitation 2'],
    ['link 13'],
  ])
})

it('keeps the numbers of users when the list of members does not load, and asks for it only when needed', async () => {
  answer.data = [{ ...entry, id: 1, action: 'site.updated' }]
  show()
  expect(await screen.findByText('Shop')).toBeVisible()
  expect(members).not.toHaveBeenCalled()
  cleanup()
  members.mockRejectedValue(new Error('refused'))
  answer.data = [{ ...entry, id: 1, action: 'membership.left', target_type: 'membership', target_id: 4 }]
  show()
  expect(await screen.findByText('membership 4')).toBeVisible()
  expect(screen.queryByRole('alert')).toBeNull()
})
