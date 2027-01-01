import '@testing-library/jest-dom/vitest'
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider, useLocation } from '@tanstack/react-router'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'

import { SearchField } from './SearchField'

afterEach(cleanup)

/** The real router with a page that answers only when told to, so that `useSearch` stays behind the address. */
async function open(q: string) {
  const answers: Array<() => void> = []
  const root = createRootRoute()
  const route = createRoute({
    getParentRoute: () => root,
    path: '/',
    validateSearch: (raw: Record<string, unknown>) => ({ q: typeof raw.q === 'string' ? raw.q : '' }),
    loaderDeps: ({ search }) => search,
    loader: () => new Promise<void>((resolve) => { answers.push(resolve) }),
    pendingMs: 60_000,
    component: Page,
  })
  function Page() {
    const shown = (route.useSearch() as { q: string }).q
    const navigate = route.useNavigate()
    const value = useLocation({ select: (location) => (location.search as { q?: string }).q ?? '' })
    return (
      <>
        <output>{shown}</output>
        <SearchField label="Search" placeholder="Search" value={value} onSearch={(next) => void navigate({ search: { q: next } })} />
      </>
    )
  }
  const router = createRouter({ routeTree: root.addChildren([route]), history: createMemoryHistory({ initialEntries: [`/?q=${q}`] }) })
  render(<RouterProvider router={router} />)
  const answer = () => act(async () => { answers.splice(0).forEach((resolve) => resolve()) })
  await waitFor(() => expect(answers).toHaveLength(1))
  await answer()
  const input = await screen.findByRole('searchbox')
  input.focus()
  expect(input).toHaveFocus()
  const type = (text: string) => fireEvent.input(input, { target: { value: text } })
  return {
    input,
    type,
    submit: (text: string) => { type(text); fireEvent.click(screen.getByRole('button')) },
    back: () => act(async () => { router.history.back() }),
    /** Lets all waiting pages answer and checks what the page then shows. */
    settle: async (shown: string) => {
      await waitFor(async () => { await answer(); expect(screen.getByRole('status')).toHaveTextContent(new RegExp(`^${shown}$`)) })
    },
  }
}

it('keeps what is typed while a cleared search loads, also after leaving the field', async () => {
  const page = await open('signup')
  page.type('')
  page.type('pur')
  page.input.blur()
  expect(page.input).not.toHaveFocus()
  expect(screen.getByRole('status')).toHaveTextContent('signup')
  await page.settle('')
  expect(page.input).toHaveValue('pur')
})

it('clears a search that is still loading and does not bring it back', async () => {
  const page = await open('')
  page.submit('signup')
  page.type('')
  expect(page.input).toHaveValue('')
  await page.settle('')
  expect(page.input).toHaveValue('')
})

it('keeps what is typed after several searches, also when one repeats', async () => {
  const page = await open('')
  for (const text of ['signup', 'purchase', 'signup']) page.submit(text)
  page.type('draft')
  await page.settle('signup')
  expect(page.input).toHaveValue('draft')
})

it('follows Back over text that was not sent', async () => {
  const page = await open('purchase')
  page.submit('signup')
  await page.settle('signup')
  page.type('draft')
  expect(page.input).toHaveFocus()
  await page.back()
  await page.settle('purchase')
  expect(page.input).toHaveValue('purchase')
})

it('follows Back after a cleared search was sent again', async () => {
  const page = await open('')
  page.submit('signup')
  await page.settle('signup')
  page.type('')
  page.submit('signup')
  page.type('draft')
  expect(page.input).toHaveFocus()
  await page.back()
  await page.settle('')
  expect(page.input).toHaveValue('')
})
