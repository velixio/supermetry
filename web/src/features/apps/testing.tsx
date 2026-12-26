import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import type { ReactNode } from 'react'

import { AuthorizationProvider } from '@/lib/authorization'
import { settle } from '@/test/settle'

import type { AppIssueRow } from './api'

/** For an owner of the organization. */
export function renderWithQuery(children: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(<QueryClientProvider client={client}><AuthorizationProvider membership={{ role: 'owner' }}>{children}</AuthorizationProvider></QueryClientProvider>)
}

/** Like renderWithQuery, and waits until the component has its data. */
export async function renderSettled(children: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const view = render(<QueryClientProvider client={client}>{children}</QueryClientProvider>)
  await settle({ client })
  return view
}

/** Opens a Select by keyboard and chooses an option; jsdom does not scroll. */
export async function choose(label: string, option: string) {
  Element.prototype.scrollIntoView ??= () => undefined
  fireEvent.keyDown(screen.getByRole('combobox', { name: label }), { key: 'Enter' })
  fireEvent.click(await screen.findByRole('option', { name: option }))
}

export const issueRow = (over: Partial<AppIssueRow> = {}): AppIssueRow => ({
  id: 11, title: 'Segfault in renderer', kind: 'crash', error_type: 'SIGSEGV', status: 'open',
  first_seen: '2026-11-01T10:00:00Z', last_seen: '2026-11-14T10:00:00Z', first_release: '1.0.0', last_release: '1.2.0',
  events: 42, users: 9, sparkline: [1, 2, 0, 5], assignee_user_id: null, assignee_name: '', priority: 'medium', ...over,
})
