import '@testing-library/jest-dom/vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { WaitingForEvent } from '@/components/EmptyState'
import { switchLocale } from '@/lib/i18n'

import { TrafficGrid } from './TrafficGrid'

describe('TrafficGrid', () => {
  afterEach(cleanup)

  it('waits for the first event before suggesting other dates', () => {
    render(<WaitingForEvent.Provider value><TrafficGrid metric="visitors" rows={[]} timezone="UTC" /></WaitingForEvent.Provider>)
    expect(screen.getByText('Waiting for the first event')).toBeVisible()
    expect(screen.queryByText('Widen the range or check tracking.')).toBeNull()
  })

  it('names the weekdays in the language of the page, not that of the browser', async () => {
    await switchLocale('ko')
    try {
      render(<TrafficGrid metric="visitors" rows={[{ weekday: 1, hour_of_day: 13, visitors: 89 }]} timezone="UTC" />)
      const total = screen.getByRole('gridcell', { name: /^월요일 합계: / })
      expect(total).toHaveTextContent(/89$/)
      expect(total).not.toHaveAttribute('aria-label')
      expect(screen.queryByText(/Monday|Mon\b/)).not.toBeInTheDocument()
    } finally {
      await switchLocale('en')
    }
  })

  it('moves left to later hours and right to earlier hours in Arabic', async () => {
    await switchLocale('ar')
    try {
      render(<TrafficGrid metric="visitors" rows={[{ weekday: 1, hour_of_day: 1, visitors: 2 }]} timezone="UTC" />)
      const cells = screen.getAllByRole('gridcell').filter((cell) => cell.tagName === 'BUTTON')
      fireEvent.keyDown(cells[0], { key: 'ArrowLeft' })
      expect(cells[1]).toHaveFocus()
      fireEvent.keyDown(cells[1], { key: 'ArrowRight' })
      expect(cells[0]).toHaveFocus()
      fireEvent.keyDown(cells[0], { key: 'ArrowRight' })
      expect(cells[0]).toHaveFocus()
    } finally {
      await switchLocale('en')
    }
  })

  it('renders all cells, readable margins, peak windows, weekday share, a legend, and a portalled tooltip', () => {
    render(<TrafficGrid dateRange={{ from: '2026-09-28', to: '2026-09-30' }} metric="visitors" rows={[
      { weekday: 1, hour_of_day: 13, visitors: 89 },
      { weekday: 2, hour_of_day: 13, visitors: 40 },
    ]} timezone="America/New_York" locale="en-GB" />)

    expect(screen.getAllByRole('gridcell').filter((cell) => cell.tagName === 'BUTTON')).toHaveLength(168)
    expect(screen.getByText('Busiest: Monday 13:00, 89 visitors')).toBeVisible()
    expect(screen.getByText('Quietest weekday: Wednesday')).toBeVisible()
    expect(screen.getByRole('gridcell', { name: 'Monday total: 89 visitors' })).toHaveTextContent(/89$/)
    expect(screen.getByLabelText('13:00 total: 129 visitors')).toBeVisible()
    expect(screen.getByLabelText('Traffic intensity legend').children).toHaveLength(5)
    expect(screen.getByRole('heading', { name: 'Peak windows' })).toBeVisible()
    expect(screen.getByText('Monday 13:00, 89 visitors')).toBeVisible()
    expect(screen.getByText('Tuesday 13:00, 40 visitors')).toBeVisible()
    expect(screen.getByText('Weekdays 100%')).toBeVisible()
    expect(screen.getByText('Weekends 0%')).toBeVisible()
    const peak = screen.getByRole('gridcell', { name: 'Monday 13:00: 89 visitors' })
    expect(peak).toHaveAttribute('data-busiest', 'true')
    fireEvent.focus(peak)
    expect(screen.getByRole('tooltip')).toHaveTextContent('Monday13:0089 visitors')
    expect(screen.getByRole('tooltip').parentElement).toBe(document.body)
    expect(screen.getByRole('tooltip')).toHaveClass('pointer-events-none')
  })

  it('describes the range, total, peak, and low and relates the interactive grid to it', () => {
    render(<TrafficGrid dateRange={{ from: '2026-09-28', to: '2026-09-30' }} metric="visitors" rows={[
      { weekday: 1, hour_of_day: 13, visitors: 89 },
      { weekday: 2, hour_of_day: 13, visitors: 40 },
    ]} timezone="America/New_York" locale="en-GB" />)

    const summary = screen.getByText(
      'Weekly rhythm from 28 Sept 2026 to 30 Sept 2026. Total 129 visitors. Peak 89 on Monday at 13:00. Low 0 on Monday at 00:00.',
    )
    expect(summary).toHaveClass('sr-only')
    expect(screen.getAllByText('Busiest: Monday 13:00, 89 visitors')).toHaveLength(1)
    const grid = screen.getByRole('grid', { name: 'Weekly traffic by weekday and hour' })
    expect(grid).toHaveAttribute('aria-describedby', summary.id)
    expect(screen.getByRole('table', { name: 'Weekly traffic data' })).toBeInTheDocument()
  })

  it('uses no label, value, or tick token smaller than 12px and gives rows and hourly bars room', () => {
    const { container } = render(<TrafficGrid metric="visitors" rows={[]} timezone="UTC" locale="en-GB" />)
    const classNames = [...container.querySelectorAll<HTMLElement>('[class]')].map((node) => node.className).join(' ')

    expect(classNames).not.toMatch(/text-\[(?:8|9|10|11)px\]/)
    expect(container.querySelector('[role="row"][data-weekday-row]')).toHaveClass('min-h-7')
    expect(screen.getByRole('rowheader', { name: 'Hourly totals' }).parentElement).toHaveClass('min-h-10')
  })

  it('has one tab stop and supports arrows plus Home and End within weekday rows', () => {
    render(<TrafficGrid metric="pageviews" rows={[]} timezone="UTC" locale="en-US" />)
    const sundayMidnight = screen.getByRole('gridcell', { name: 'Sunday 12 AM: 0 pageviews' })
    const sundayOne = screen.getByRole('gridcell', { name: 'Sunday 1 AM: 0 pageviews' })
    const mondayMidnight = screen.getByRole('gridcell', { name: 'Monday 12 AM: 0 pageviews' })

    expect(screen.getAllByRole('gridcell').filter((cell) => cell.tabIndex === 0)).toHaveLength(1)
    sundayMidnight.focus()
    fireEvent.keyDown(sundayMidnight, { key: 'ArrowRight' })
    expect(sundayOne).toHaveFocus()
    fireEvent.keyDown(sundayOne, { key: 'ArrowDown' })
    const mondayOne = screen.getByRole('gridcell', { name: 'Monday 1 AM: 0 pageviews' })
    expect(mondayOne).toHaveFocus()
    fireEvent.keyDown(mondayOne, { key: 'Home' })
    expect(mondayMidnight).toHaveFocus()
    fireEvent.keyDown(mondayMidnight, { key: 'End' })
    expect(screen.getByRole('gridcell', { name: 'Monday 11 PM: 0 pageviews' })).toHaveFocus()
  })

  it('shows a tapped cell value in the summary line', () => {
    render(<TrafficGrid metric="visitors" rows={[{ weekday: 1, hour_of_day: 13, visitors: 89 }]} timezone="UTC" locale="en-US" />)
    fireEvent.pointerDown(screen.getByRole('gridcell', { name: 'Monday 1 PM: 89 visitors' }), { pointerType: 'touch' })
    expect(screen.getByText('Monday 1 PM: 89 visitors')).toBeVisible()
  })

  it('reserves the weekly strip height while loading and renders the empty state', () => {
    const { rerender } = render(<TrafficGrid isLoading metric="visitors" rows={[]} timezone="UTC" />)
    expect(screen.getByLabelText('Loading traffic by hour')).toHaveClass('min-h-56')
    rerender(<TrafficGrid metric="visitors" rows={[]} timezone="UTC" />)
    expect(screen.getByText('No traffic in this range')).toBeVisible()
  })

  it('offers the first day with raw data when the range starts before it', () => {
    const onShorten = vi.fn()
    render(<TrafficGrid error={{ detail: 'Data for this view is available from Oct 1, 2026.', available_from: '2026-10-01' }} metric="visitors" rows={[]} timezone="UTC" locale="en-US" onShorten={onShorten} />)
    expect(screen.getAllByRole('status').some((one) => one.textContent?.includes('Data for this view is available from Oct 1, 2026.'))).toBe(true)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Show from Oct 1, 2026' }))
    expect(onShorten).toHaveBeenCalledWith('2026-10-01')
  })

  it('shows a retry action for an ordinary error', () => {
    const onRetry = vi.fn()
    render(<TrafficGrid error={{ detail: 'Request failed' }} metric="visitors" rows={[]} timezone="UTC" onRetry={onRetry} />)
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(onRetry).toHaveBeenCalledOnce()
  })

  it('inspects a cell on activation and marks the inspected cell', () => {
    const open = vi.fn()
    render(<TrafficGrid dateRange={{ from: '2026-09-28', to: '2026-09-30' }} metric="visitors" rows={[
      { weekday: 1, hour_of_day: 13, visitors: 89 },
    ]} timezone="UTC" locale="en-GB" inspect={{ selected: { dimension: 'weekday_hour', values: ['1', '13'] }, can: () => true, open }} />)

    const cell = screen.getByRole('gridcell', { name: 'Monday 13:00: 89 visitors' })
    expect(cell).toHaveAttribute('aria-selected', 'true')
    expect(cell).toHaveAccessibleDescription('Select a cell to inspect it.')
    expect(screen.getByRole('gridcell', { name: 'Monday 14:00: 0 visitors' })).toHaveAttribute('aria-selected', 'false')
    fireEvent.click(cell)
    expect(open).toHaveBeenCalledWith({ dimension: 'weekday_hour', values: ['1', '13'] }, cell)
  })

  it('keeps cells inert without an inspect control', () => {
    render(<TrafficGrid dateRange={{ from: '2026-09-28', to: '2026-09-30' }} metric="visitors" rows={[
      { weekday: 1, hour_of_day: 13, visitors: 89 },
    ]} timezone="UTC" locale="en-GB" />)

    const cell = screen.getByRole('gridcell', { name: 'Monday 13:00: 89 visitors' })
    expect(cell).not.toHaveAttribute('aria-selected')
    expect(cell).not.toHaveAttribute('aria-describedby')
  })
})

it('explains repeated visitors in the hourly sums visually and on daily totals', () => {
  const rows = [9, 14].map((hour_of_day) => ({ weekday: 1, hour_of_day, visitors: 1 }))
  const view = render(<TrafficGrid metric="visitors" rows={rows} timezone="UTC" locale="en-GB" />)
  const explanation = 'Totals add up hourly visitor counts. The same person can count more than once.'
  expect(screen.getByText(explanation, { selector: '[id]' })).toBeVisible()
  expect(screen.getByRole('grid')).toHaveAccessibleDescription(/Totals add up hourly visitor counts/)
  expect(screen.getByRole('gridcell', { name: 'Monday total: 2 visitors' })).toHaveAccessibleDescription(explanation)
  view.rerender(<TrafficGrid metric="pageviews" rows={rows} timezone="UTC" />)
  expect(screen.queryByText(explanation)).toBeNull()
  view.unmount()
})
