import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'

import { DatePicker, type DatePickerLabels } from './DatePicker'
import { FilterBar } from './FilterBar'
import { LiveBadge } from './LiveBadge'
import { dashboardSearch } from '../lib/search'

const labels: DatePickerLabels = {
  period: 'Date range',
  periods: {
    today: 'Today',
    yesterday: 'Yesterday',
    '7d': 'Last 7 days',
    '28d': 'Last 28 days',
    '30d': 'Last 30 days',
    '91d': 'Last 91 days',
    '6mo': 'Last 6 months',
    '12mo': 'Last 12 months',
    month: 'This month',
    last_month: 'Last month',
    year: 'This year',
    custom: 'Custom',
  },
  from: 'From',
  to: 'To',
  compare: 'Compare',
  comparisons: {
    off: 'No comparison',
    previous_period: 'Previous period',
    previous_year: 'Previous year',
  },
}

beforeAll(() => {
  Element.prototype.scrollIntoView = vi.fn()
})

afterEach(cleanup)

describe('DatePicker', () => {
  it('changes the page only when both days are chosen, and drops half a choice on closing', () => {
    vi.useFakeTimers({ now: new Date('2026-12-24T03:00:00Z'), toFake: ['Date'] })
    try {
      const onChange = vi.fn()
      const search = dashboardSearch.parse({ period: '30d' })
      // Still December 23 in New York.
      render(<DatePicker timezone="America/New_York" search={search} dateRange={{ from: '2026-11-24', to: '2026-12-23' }} labels={labels} onChange={onChange} />)
      const button = screen.getByRole('button', { name: /date range/i })
      const shown = button.textContent
      const day = (name: string) => screen.getByRole('button', { name: `Choose ${name}` })
      fireEvent.click(button)
      expect(day('December 24, 2026')).toBeDisabled()
      expect(day('December 23, 2026')).toBeEnabled()
      fireEvent.click(day('December 9, 2026'))
      expect(onChange).not.toHaveBeenCalled()
      expect(button).toHaveTextContent(shown!)
      expect(screen.getByRole('status')).toHaveTextContent('December 9, 2026 – Select end')
      fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
      expect(screen.queryByRole('grid')).not.toBeInTheDocument()

      fireEvent.click(button)
      expect(day('December 9, 2026')).toHaveAttribute('aria-pressed', 'false')
      fireEvent.click(day('December 9, 2026'))
      fireEvent.click(day('December 12, 2026'))
      expect(onChange).toHaveBeenCalledExactlyOnceWith({ ...search, period: 'custom', from: '2026-12-09', to: '2026-12-12' })
    } finally {
      vi.useRealTimers()
    }
  })

  it.each([
    ['America/Los_Angeles', '2026-07-01T03:00:00Z', 'June 30, 2026'],
    ['Pacific/Auckland', '2026-06-30T13:00:00Z', 'July 1, 2026'],
  ])('opens in the month of today in the zone of the project, %s', (timezone, now, today) => {
    vi.useFakeTimers({ now: new Date(now), toFake: ['Date'] })
    try {
      render(<DatePicker timezone={timezone} search={dashboardSearch.parse({ period: '7d' })} labels={labels} onChange={vi.fn()} />)
      fireEvent.click(screen.getByRole('button', { name: /date range/i }))
      const month = new Intl.DateTimeFormat('en', { month: 'long', year: 'numeric' }).format(new Date(`${today} 12:00`))
      expect(screen.getByText(month)).toBeVisible()
      expect(screen.getByRole('button', { name: `Choose ${today}` })).toBeEnabled()
    } finally {
      vi.useRealTimers()
    }
  })

  it('reopens on today after leaving a custom range in another month', () => {
    vi.useFakeTimers({ now: new Date('2026-12-24T03:00:00Z'), toFake: ['Date'] })
    try {
      const onChange = vi.fn()
      const search = dashboardSearch.parse({ period: 'custom', from: '2026-08-01', to: '2026-08-15' })
      const props = { timezone: 'America/New_York', labels, onChange }
      const { rerender } = render(<DatePicker {...props} search={search} />)
      const button = screen.getByRole('button', { name: /date range/i })
      fireEvent.click(button)
      expect(screen.getByRole('button', { name: 'Choose August 1, 2026' })).toHaveAttribute('aria-pressed', 'true')
      fireEvent.click(screen.getByRole('combobox', { name: 'Preset' }))
      fireEvent.click(screen.getByRole('option', { name: 'Today' }))
      expect(onChange).toHaveBeenLastCalledWith({ ...search, period: 'today', from: undefined, to: undefined })
      // The old dates can still be in the address.
      rerender(<DatePicker {...props} search={{ ...search, period: 'today' }} />)
      fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
      fireEvent.click(button)
      expect(screen.getByRole('button', { name: 'Choose December 23, 2026' })).toHaveAttribute('aria-pressed', 'true')
      expect(screen.queryByRole('button', { name: 'Choose August 1, 2026' })).toBeNull()
    } finally {
      vi.useRealTimers()
    }
  })

  it('starts a custom range from the days on the page', () => {
    vi.useFakeTimers({ now: new Date('2026-12-24T12:00:00Z'), toFake: ['Date'] })
    try {
      const onChange = vi.fn()
      const search = dashboardSearch.parse({ period: '7d' })
      render(<DatePicker timezone="UTC" search={search} labels={labels} onChange={onChange} />)
      fireEvent.click(screen.getByRole('button', { name: /date range/i }))
      fireEvent.click(screen.getByRole('combobox', { name: 'Preset' }))
      fireEvent.click(screen.getByRole('option', { name: 'Custom' }))
      expect(onChange).toHaveBeenLastCalledWith({ ...search, period: 'custom', from: '2026-12-18', to: '2026-12-24' })
      // No comparison unless the page says that it uses one.
      expect(screen.queryByTestId('compare-control')).not.toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })

  it('names the preset and the dates in one button', () => {
    render(
      <DatePicker
        timezone="UTC"
        search={dashboardSearch.parse({})}
        dateRange={{ from: '2026-10-20', to: '2026-11-18' }}
        labels={labels}
        onChange={vi.fn()}
      />,
    )
    expect(screen.getByRole('button', { name: /date range/i })).toHaveTextContent('Last 30 days · Oct 20 – Nov 18')
  })

  it('shows the year when the range crosses a year', () => {
    render(
      <DatePicker
        timezone="UTC"
        search={dashboardSearch.parse({ period: '30d' })}
        dateRange={{ from: '2026-12-20', to: '2027-01-18' }}
        labels={labels}
        onChange={vi.fn()}
      />,
    )
    expect(screen.getByRole('button', { name: /date range/i })).toHaveTextContent('Dec 20, 2026 – Jan 18, 2027')
  })

  it('lists every period in calendar order', () => {
    render(
      <DatePicker
        timezone="UTC"
        search={dashboardSearch.parse({})}
        labels={labels}
        onChange={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: /date range/i }))
    fireEvent.click(screen.getByRole('combobox', { name: 'Preset' }))
    expect(screen.getAllByRole('option').map((option) => option.textContent)).toEqual([
      'Today',
      'Yesterday',
      'Last 7 days',
      'Last 28 days',
      'Last 30 days',
      'Last 91 days',
      'Last 6 months',
      'Last 12 months',
      'This month',
      'Last month',
      'This year',
      'Custom',
    ])
  })

  it('merges compare into one control that names its state and lists every choice', () => {
    render(
      <DatePicker
        timezone="UTC"
        showCompare
        search={dashboardSearch.parse({})}
        labels={labels}
        onChange={vi.fn()}
      />,
    )

    expect(screen.getByRole('combobox', { name: 'Compare' })).toHaveTextContent('Compare: No comparison')
    fireEvent.click(screen.getByRole('combobox', { name: 'Compare' }))
    expect(screen.getByRole('option', { name: 'No comparison' })).toBeVisible()
    expect(screen.getByRole('option', { name: 'Previous period' })).toBeVisible()
    expect(screen.getByRole('option', { name: 'Previous year' })).toBeVisible()
  })

  it('emits period and compare changes while preserving filters', () => {
    const onChange = vi.fn()
    const search = dashboardSearch.parse({ f: ['country:is:IN'] })
    render(
      <DatePicker showCompare timezone="UTC" search={search} labels={labels} onChange={onChange} />,
    )

    fireEvent.click(screen.getByRole('button', { name: /date range/i }))
    fireEvent.click(screen.getByRole('combobox', { name: 'Preset' }))
    fireEvent.click(screen.getByRole('option', { name: 'Last 7 days' }))
    expect(onChange).toHaveBeenLastCalledWith({ ...search, period: '7d' })
    fireEvent.click(screen.getByRole('combobox', { name: 'Compare' }))
    fireEvent.click(screen.getByRole('option', { name: 'Previous year' }))
    expect(onChange).toHaveBeenLastCalledWith({
      ...search,
      compare: 'previous_year',
    })
  })

  it.each([
    'today',
    'yesterday',
    '7d',
    '28d',
    '30d',
    '91d',
    '6mo',
    '12mo',
    'month',
    'last_month',
    'year',
  ] as const)(
    'sets the %s search period while preserving other state',
    (period) => {
      const onChange = vi.fn()
      const search = dashboardSearch.parse({
        period: period === '30d' ? '7d' : '30d',
        f: ['country:is:IN'],
        compare: 'previous_period',
      })
      render(
        <DatePicker showCompare timezone="UTC" search={search} labels={labels} onChange={onChange} />,
      )

      fireEvent.click(screen.getByRole('button', { name: /date range/i }))
      fireEvent.click(screen.getByRole('combobox', { name: 'Preset' }))
      fireEvent.click(screen.getByRole('option', { name: labels.periods[period] }))

      expect(onChange).toHaveBeenCalledWith({ ...search, period })
    },
  )

  it('selects a custom range from the calendar while preserving filters', () => {
    const onChange = vi.fn()
    const search = dashboardSearch.parse({
      period: 'custom',
      from: '2026-10-01',
      to: '2026-10-07',
      f: ['country:is:IN'],
    })
    render(<DatePicker showCompare timezone="UTC" search={search} labels={labels} onChange={onChange} />)

    fireEvent.click(screen.getByRole('button', { name: /date range/i }))
    fireEvent.click(screen.getByRole('button', { name: 'Choose October 10, 2026' }))
    expect(onChange).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: 'Choose October 12, 2026' }))
    expect(onChange).toHaveBeenLastCalledWith({ ...search, period: 'custom', from: '2026-10-10', to: '2026-10-12' })
  })
})

describe('FilterBar', () => {
  it('shows one invalid-filter notice and removes a chip by index', () => {
    const onRemove = vi.fn()
    const client = new QueryClient({ defaultOptions: { queries: { enabled: false } } })
    render(
      <QueryClientProvider client={client}>
        <FilterBar
          siteId={7}
          canEdit
          filters={[
            { dimension: 'country', operator: 'is', values: ['IN'] },
          ]}
          dropped={['bad', 'also-bad']}
          invalidNotice="Some filters were removed"
          onApply={vi.fn()}
          onRemove={onRemove}
        />
      </QueryClientProvider>,
    )

    expect(screen.getAllByRole('status')).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: 'Remove filter: Country is India' }))
    expect(onRemove).toHaveBeenCalledWith(0)
  })
})

describe('LiveBadge', () => {
  it('exposes visitor count and toggle state without relying on color', () => {
    const onToggle = vi.fn()
    render(
      <LiveBadge
        count={3}
        enabled
        label={(count) => `${count} visitors now`}
        disableLabel="Pause live updates"
        enableLabel="Resume live updates"
        onToggle={onToggle}
      />,
    )

    const button = screen.getByRole('button', { name: 'Pause live updates' })
    expect(button.getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByText('3 visitors now')).toBeTruthy()
    fireEvent.click(button)
    expect(onToggle).toHaveBeenCalledOnce()
  })
})

describe('imported data search state', () => {
  it('includes imported data by default and preserves an explicit toggle', () => {
    expect(dashboardSearch.parse({}).include_imported).toBe(true)
    expect(dashboardSearch.parse({ include_imported: false }).include_imported).toBe(false)
    expect(dashboardSearch.parse({ include_imported: 'false' }).include_imported).toBe(false)
  })
})
