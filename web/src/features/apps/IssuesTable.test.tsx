import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))
vi.mock('@tanstack/react-router', () => ({
  Link: ({ children, to, params }: { children: React.ReactNode; to: string; params: Record<string, string> }) => <a href={Object.entries(params).reduce((href, [key, value]) => href.replace('$' + key, value), to)}>{children}</a>,
}))

import { tabsWithoutTheirPanel } from '@/components/ui/tabsTestUtils'

import { Sparkline } from './Sparkline'
import { IssuesTable } from './IssuesTable'
import { parseAppIssuesSearch, type AppIssuesSearch } from './search'
import { issueRow, renderWithQuery } from './testing'

function Harness({ initial = parseAppIssuesSearch({}) }: { initial?: AppIssuesSearch }) {
  const [search, setSearch] = useState(initial)
  return <IssuesTable org="acme" site="desk" siteId={7} timezone="UTC" search={search} onSearch={setSearch} />
}

describe('IssuesTable', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    privateRequest.mockImplementation((_method: string, path: string) => {
      if (path.includes('/issues')) return Promise.resolve({ issues: [issueRow()], total: 120, next_offset: 50 })
      return Promise.resolve({ releases: [] })
    })
  })
  afterEach(cleanup)

  const issueCalls = () => privateRequest.mock.calls.map(([, path]) => String(path)).filter((path) => path.includes('/issues'))

  it('requests open issues first and renders the row details', async () => {
    renderWithQuery(<Harness />)
    expect(await screen.findByRole('link', { name: 'Segfault in renderer' })).toHaveAttribute('href', '/app/acme/desk/issues/11')
    expect(issueCalls()[0]).toContain('status=open')
    expect(screen.getByText('SIGSEGV')).toBeInTheDocument()
    expect(screen.getByRole('cell', { name: '1.0.0 → 1.2.0' })).toBeInTheDocument()
    expect(screen.getByText('42')).toBeInTheDocument()
  })

  it('shows one query bar and leaves repeated types and matching statuses out of the row', async () => {
    privateRequest.mockImplementation((_method: string, path: string) => path.includes('/issues')
      ? Promise.resolve({ issues: [issueRow({ title: 'TypeError: missing total', error_type: 'TypeError', kind: 'error' })], total: 1 })
      : Promise.resolve({ releases: [] }))
    renderWithQuery(<Harness />)
    const row = await screen.findByRole('row', { name: /missing total/ })
    expect(screen.getAllByRole('search')).toHaveLength(1)
    expect(within(row).queryByText('Open')).not.toBeInTheDocument()
    expect(row.textContent?.match(/TypeError/g)).toHaveLength(1)
    expect(within(row).getByText('Error')).toBeInTheDocument()
    fireEvent.mouseDown(screen.getByRole('tab', { name: 'All' }))
    expect(within(await screen.findByRole('row', { name: /missing total/ })).getByText('Open')).toBeInTheDocument()
  })

  it('applies a title by button and removes it as soon as the field clears', async () => {
    renderWithQuery(<Harness initial={parseAppIssuesSearch({ q: 'first' })} />)
    const input = screen.getByRole('searchbox', { name: 'Search title or type' })
    fireEvent.change(input, { target: { value: 'message' } })
    fireEvent.click(screen.getByRole('button', { name: 'Search title or type' }))
    await waitFor(() => expect(issueCalls().at(-1)).toContain('q=message'))
    fireEvent.input(input, { target: { value: '' } })
    await waitFor(() => expect(issueCalls().at(-1)).not.toContain('q='))
  })

  it('submits a type through the title or type filter and resets pagination', async () => {
    renderWithQuery(<Harness initial={parseAppIssuesSearch({ offset: 50 })} />)
    const input = screen.getByRole('searchbox', { name: 'Search title or type' })
    fireEvent.change(input, { target: { value: 'message' } })
    fireEvent.submit(input)
    await waitFor(() => expect(issueCalls().at(-1)).toContain('q=message'))
    expect(issueCalls().at(-1)).not.toContain('offset=50')
  })

  it('shows thirteen equal weeks for a steady 91-day trend', () => {
    const { container } = render(<Sparkline values={Array(91).fill(1)} period="Last 91 days" />)
    const bars = container.querySelectorAll('rect')
    expect(bars).toHaveLength(13)
    for (const bar of bars) expect(bar).toHaveAttribute('height', '20')
    expect(screen.getByRole('img')).toHaveAccessibleName(`Trend · Last 91 days · Events / 7 days${' · 7'.repeat(13)}`)
  })

  it('keeps bars inside active days across 181 alternating days', () => {
    const values = Array.from({ length: 181 }, (_, i) => (i + 1) % 2)
    const { container } = render(<Sparkline values={values} />)
    const bars = container.querySelectorAll('rect')
    expect(bars).toHaveLength(91)
    const step = 80 / values.length
    bars.forEach((bar, i) => {
      const x = Number(bar.getAttribute('x'))
      const width = Number(bar.getAttribute('width'))
      expect(width).toBeGreaterThan(0)
      expect(x).toBeGreaterThan(2 * i * step)
      expect(x + width).toBeLessThan((2 * i + 1) * step)
    })
  })

  it('draws separate bars for active days, including a one-day range', () => {
    const { container, rerender } = render(<Sparkline values={[1, 0, 5]} />)
    expect(screen.getByRole('img', { name: 'Trend · 3 days · Events / 1 day · 1 · 0 · 5' })).toBeInTheDocument()
    const bars = container.querySelectorAll('rect')
    expect(bars).toHaveLength(2)
    expect(bars[0]).toHaveAttribute('height', '4')
    expect(bars[1]).toHaveAttribute('height', '20')
    rerender(<Sparkline values={[1]} />)
    expect(container.querySelector('rect')).toHaveAttribute('height', '20')
    rerender(<Sparkline values={[0]} />)
    expect(container.querySelector('rect')).toBeNull()
  })

  it('changes the request status when a tab is chosen', async () => {
    renderWithQuery(<Harness />)
    await screen.findByRole('link', { name: 'Segfault in renderer' })
    expect(tabsWithoutTheirPanel()).toEqual([])
    fireEvent.mouseDown(screen.getByRole('tab', { name: 'Regressed' }))
    await waitFor(() => expect(issueCalls().some((path) => path.includes('status=regressed'))).toBe(true))
    fireEvent.mouseDown(screen.getByRole('tab', { name: 'All' }))
    await waitFor(() => expect(issueCalls().length).toBeGreaterThan(2))
    expect(issueCalls().at(-1)).not.toContain('status=')
  })

  it('reverses the active sort and resets pagination when changing columns', async () => {
    renderWithQuery(<Harness initial={parseAppIssuesSearch({ offset: 50 })} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Last seen' }))
    await waitFor(() => expect(issueCalls().at(-1)).toContain('sort=last_seen_asc'))
    expect(issueCalls().at(-1)).not.toContain('offset=50')
    expect(await screen.findByRole('columnheader', { name: 'Last seen' })).toHaveAttribute('aria-sort', 'ascending')
    fireEvent.click(screen.getByRole('button', { name: 'First seen' }))
    await waitFor(() => expect(issueCalls().at(-1)).toContain('sort=first_seen'))
  })

  it('pages with the offset the API returns', async () => {
    renderWithQuery(<Harness />)
    await screen.findByRole('link', { name: 'Segfault in renderer' })
    const next = screen.getByRole('button', { name: 'Next page' })
    expect(screen.getByRole('button', { name: 'Previous page' })).toHaveAttribute('aria-disabled', 'true')
    next.focus()
    fireEvent.click(next)
    await waitFor(() => expect(issueCalls().some((path) => path.includes('offset=50'))).toBe(true))
    await screen.findByRole('link', { name: 'Segfault in renderer' })
    expect(next).toHaveFocus()
  })

  it('filters by Electron process through the search query', async () => {
    renderWithQuery(<Harness initial={parseAppIssuesSearch({ process: 'renderer', query: 'level:fatal' })} />)
    await screen.findByRole('link', { name: 'Segfault in renderer' })
    expect(new URLSearchParams(issueCalls()[0].split('?')[1]).get('query')).toBe('level:fatal process:renderer')
    expect(screen.getByRole('combobox', { name: 'Process' })).toBeInTheDocument()
  })
})
