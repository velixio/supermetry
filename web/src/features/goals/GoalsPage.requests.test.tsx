import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { GoalsPage } from './GoalsPage'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const input = { kind: 'page', match: 'exact', value: '/thanks', name: 'Signup' }
const goal = { id: 11, site_id: 7, ...input }

function openGoals(existing: boolean, saved: typeof goal = goal) {
  const writes: unknown[] = []
  let goals = existing ? [saved] : []
  vi.stubGlobal('fetch', async (request: Request) => {
    const path = new URL(request.url).pathname
    if (path === '/api/private/query') {
      return Response.json({ rows: goals.map(({ id }) => ({ goal: String(id), conversions: 8 })), totals: { visits: 40 } })
    }
    if (request.method === 'GET' && path === '/api/private/sites/7/goals') return Response.json(goals)
    if (request.method === 'DELETE') {
      goals = []
      return new Response(null, { status: 204 })
    }
    const body = await request.json()
    writes.push({ path, method: request.method, body })
    goals = [{ ...goal, ...body }]
    return Response.json(goals[0])
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['stats', 8], {})
  render(<QueryClientProvider client={client}>
    <GoalsPage siteId={7} dateRange={{ from: '2026-10-01', to: '2026-10-07' }} />
  </QueryClientProvider>)
  return { client, writes }
}

it('sends only editable fields through the API client when renaming a fetched goal', async () => {
  const { client, writes } = openGoals(true)
  client.setQueryData(['stats', 7, 'breakdown'], {})
  fireEvent.click(await screen.findByRole('button', { name: 'Edit Signup' }))
  fireEvent.change(screen.getByLabelText('Goal name'), { target: { value: 'Joined' } })
  fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  expect(await screen.findByText('Joined')).toBeVisible()
  expect(client.getQueryState(['stats', 7, 'breakdown'])?.isInvalidated).toBe(true)
  expect(client.getQueryState(['stats', 8])?.isInvalidated).toBe(false)
  expect(writes).toEqual([{ path: '/api/private/goals/11', method: 'PATCH', body: { ...input, name: 'Joined' } }])
})

it('drops the property condition of an event when the goal becomes a page', async () => {
  const saved = { ...goal, kind: 'event', value: 'signup', prop_key: 'plan', prop_value: 'pro' }
  const { writes } = openGoals(true, saved)
  fireEvent.click(await screen.findByRole('button', { name: 'Edit Signup' }))
  const editor = screen.getByRole('button', { name: 'Save changes' }).closest('form')!
  fireEvent.change(editor.querySelector('#goal-kind')!, { target: { value: 'page' } })
  fireEvent.change(within(editor).getByLabelText('Goal value'), { target: { value: '/thanks' } })
  fireEvent.click(within(editor).getByRole('button', { name: 'Save changes' }))
  await waitFor(() => expect(writes).toEqual([{ path: '/api/private/goals/11', method: 'PATCH', body: input }]))
})

it('refreshes a completed period after creating a goal', async () => {
  const { client } = openGoals(false)
  await waitFor(() => expect(client.getQueriesData({ queryKey: ['stats', 7] })[0]?.[1]).toMatchObject({ rows: [] }))
  fireEvent.change(screen.getByLabelText('Goal name'), { target: { value: input.name } })
  fireEvent.change(screen.getByLabelText('Goal value'), { target: { value: input.value } })
  const editor = screen.getByLabelText('Goal name').closest('form')!
  fireEvent.click(within(editor).getByRole('button', { name: 'Create goal' }))
  expect(await screen.findByText('8')).toBeVisible()
  expect(screen.getByText('20%')).toBeVisible()
})

it('refreshes the goal breakdown after deletion', async () => {
  const { client } = openGoals(true)
  expect(await screen.findByText('8')).toBeVisible()
  fireEvent.click(screen.getByRole('button', { name: 'Delete Signup' }))
  fireEvent.click(await screen.findByRole('button', { name: 'Delete goal' }))
  await waitFor(() => expect(client.getQueriesData({ queryKey: ['stats', 7] })[0]?.[1]).toMatchObject({ rows: [] }))
})

it.each(['cancel', 'save'])('keeps the draft after the last goal disappears until we %s', async (action) => {
  const { client, writes } = openGoals(true)
  fireEvent.click(await screen.findByRole('button', { name: 'Edit Signup' }))
  fireEvent.change(screen.getByLabelText('Goal name'), { target: { value: 'Draft' } })
  client.setQueryData(['goals', 7], [])
  const create = await screen.findByRole('button', { name: 'Create goal' })
  expect(screen.getByLabelText('Goal name')).toHaveValue('Draft')
  if (action === 'cancel') {
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByLabelText('Goal name')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Create a goal' }))
    expect(screen.getByLabelText('Goal name')).toHaveValue('')
    expect(writes).toEqual([])
  } else {
    fireEvent.click(create)
    await waitFor(() => expect(writes).toEqual([{ path: '/api/private/sites/7/goals', method: 'POST', body: { ...input, name: 'Draft' } }]))
  }
})
