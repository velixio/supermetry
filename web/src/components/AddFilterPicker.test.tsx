import '@testing-library/jest-dom/vitest'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

const { useSuggestions } = vi.hoisted(() => ({
  useSuggestions: vi.fn(() => ({ data: [] })),
}))

vi.mock('@/features/events/api', () => ({
  useSuggestions,
}))

import { CHANNELS } from '@/lib/channels'

import { AddFilterPicker } from './AddFilterPicker'

describe('AddFilterPicker', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('offers the fixed channel values and adds the selected channel', async () => {
    const onAdd = vi.fn()
    render(
      <AddFilterPicker
        siteId={7}
        orgId={3}
        dateRange={{ from: '2026-10-01', to: '2026-10-08' }}
        onAdd={onAdd}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Add filter' }))
    fireEvent.change(screen.getByLabelText('Dimension'), {
      target: { value: 'channel' },
    })

    const suggestions = await screen.findByRole('group', {
      name: 'Suggested values',
    })
    expect(
      within(suggestions)
        .getAllByRole('button')
        .map((button) => button.textContent),
    ).toEqual(CHANNELS)

    fireEvent.click(
      within(suggestions).getByRole('button', { name: 'Paid Social' }),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Apply filter' }))

    expect(onAdd).toHaveBeenCalledWith({
      dimension: 'channel',
      operator: 'is',
      values: ['Paid Social'],
    })
  })

  it('keeps API suggestions disabled while the debounced dimension is channel', async () => {
    render(
      <AddFilterPicker
        siteId={7}
        orgId={3}
        dateRange={{ from: '2026-10-01', to: '2026-10-08' }}
        onAdd={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Add filter' }))
    fireEvent.change(screen.getByLabelText('Dimension'), {
      target: { value: 'channel' },
    })

    await vi.waitFor(() =>
      expect(useSuggestions).toHaveBeenLastCalledWith(
        7,
        3,
        { from: '2026-10-01', to: '2026-10-08' },
        'channel',
        '',
        false,
        undefined,
      ),
    )

    fireEvent.change(screen.getByLabelText('Dimension'), {
      target: { value: 'source' },
    })

    expect(useSuggestions).toHaveBeenLastCalledWith(
      7,
      3,
      { from: '2026-10-01', to: '2026-10-08' },
      'channel',
      '',
      false,
      undefined,
    )
  })

  it('lists the new dimensions with readable labels', () => {
    render(
      <AddFilterPicker
        siteId={7}
        orgId={3}
        dateRange={{ from: '2026-10-01', to: '2026-10-08' }}
        onAdd={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Add filter' }))

    const options = within(screen.getByLabelText('Dimension'))
      .getAllByRole('option')
      .map((option) => [option.getAttribute('value'), option.textContent])
    expect(options).toEqual(expect.arrayContaining([
      ['browser_version', 'Browser version'],
      ['os_version', 'OS version'],
      ['screen_size', 'Screen size'],
      ['language', 'Language'],
      ['hostname', 'Hostname'],
      ['utm_content', 'UTM content'],
      ['utm_term', 'UTM term'],
    ]))
  })

  it.each(['region', 'city'])('takes the country of a %s filter from a list of names', (dimension) => {
    const onAdd = vi.fn()
    render(
      <AddFilterPicker
        siteId={7}
        orgId={3}
        dateRange={{ from: '2026-10-01', to: '2026-10-08' }}
        onAdd={onAdd}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Add filter' }))
    fireEvent.change(screen.getByLabelText('Dimension'), { target: { value: dimension } })
    fireEvent.change(screen.getByLabelText('Value'), { target: { value: 'Springfield' } })

    expect(screen.getByLabelText('Country')).toBeRequired()
    expect(screen.getByRole('button', { name: 'Apply filter' })).toBeDisabled()
    fireEvent.change(screen.getByLabelText('Country'), { target: { value: 'US' } })
    fireEvent.click(screen.getByRole('button', { name: 'Apply filter' }))

    expect(onAdd).toHaveBeenCalledWith({
      dimension,
      operator: 'is',
      values: ['Springfield', 'US'],
    })
  })

  it('chooses a country by its name and suggests the ones with visitors', async () => {
    useSuggestions.mockReturnValue({ data: [{ value: 'DE', count: 4 }] } as never)
    const onAdd = vi.fn()
    render(<AddFilterPicker siteId={7} orgId={3} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} onAdd={onAdd} />)

    fireEvent.click(screen.getByRole('button', { name: 'Add filter' }))
    fireEvent.change(screen.getByLabelText('Dimension'), { target: { value: 'country' } })
    const names = within(screen.getByLabelText('Value')).getAllByRole('option').map((option) => option.textContent)
    expect(names[0]).toBe('Choose a country')
    expect(names.slice(1, 3)).toEqual(['Afghanistan', 'Åland Islands'])
    expect(names).not.toContain('Unknown')
    expect(new Set(names).size).toBe(251)
    expect(within(screen.getByLabelText('Operator')).getAllByRole('option').map((option) => option.textContent)).toEqual(['is', 'is not'])
    expect(screen.getByRole('button', { name: 'Apply filter' })).toBeDisabled()

    fireEvent.click(screen.getByRole('button', { name: 'Germany, 4 events' }))
    expect(screen.getByLabelText('Value')).toHaveDisplayValue('Germany')
    fireEvent.click(screen.getByRole('button', { name: 'Apply filter' }))
    expect(onAdd).toHaveBeenCalledWith({ dimension: 'country', operator: 'is', values: ['DE'] })
    useSuggestions.mockReturnValue({ data: [] })
  })

  it('takes the country of a city from the suggestion', () => {
    useSuggestions.mockReturnValue({ data: [{ value: 'Paris', count: 4, country: 'FR' }, { value: 'Paris', count: 1, country: 'US' }, { value: 'Atlantis', count: 1 }] } as never)
    const onAdd = vi.fn()
    render(<AddFilterPicker siteId={7} orgId={3} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} onAdd={onAdd} />)

    fireEvent.click(screen.getByRole('button', { name: 'Add filter' }))
    fireEvent.change(screen.getByLabelText('Dimension'), { target: { value: 'city' } })
    expect(screen.getByRole('button', { name: 'Paris (France), 4 events' })).toHaveTextContent('Paris (France)')
    fireEvent.click(screen.getByRole('button', { name: 'Paris (United States), 1 events' }))
    expect(screen.getByLabelText('Country')).toHaveDisplayValue('United States')
    fireEvent.click(screen.getByRole('button', { name: 'Apply filter' }))
    expect(onAdd).toHaveBeenCalledWith({ dimension: 'city', operator: 'is', values: ['Paris', 'US'] })
    useSuggestions.mockReturnValue({ data: [] })
  })

  it('offers fixed screen-size buckets and adds the selected bucket', async () => {
    const onAdd = vi.fn()
    render(
      <AddFilterPicker
        siteId={7}
        orgId={3}
        dateRange={{ from: '2026-10-01', to: '2026-10-08' }}
        onAdd={onAdd}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Add filter' }))
    fireEvent.change(screen.getByLabelText('Dimension'), {
      target: { value: 'screen_size' },
    })

    const suggestions = await screen.findByRole('group', {
      name: 'Suggested values',
    })
    expect(
      within(suggestions)
        .getAllByRole('button')
        .map((button) => button.textContent),
    ).toEqual(['Mobile', 'Tablet', 'Laptop', 'Desktop', 'Large'])

    fireEvent.click(within(suggestions).getByRole('button', { name: 'Laptop' }))
    fireEvent.click(screen.getByRole('button', { name: 'Apply filter' }))

    expect(onAdd).toHaveBeenCalledWith({
      dimension: 'screen_size',
      operator: 'is',
      values: ['laptop'],
    })
    expect(useSuggestions).toHaveBeenLastCalledWith(
      7,
      3,
      { from: '2026-10-01', to: '2026-10-08' },
      expect.any(String),
      expect.any(String),
      false,
      undefined,
    )
  })
})
