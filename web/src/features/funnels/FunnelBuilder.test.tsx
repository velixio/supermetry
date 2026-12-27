import '@testing-library/jest-dom/vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { FunnelBuilder } from './FunnelBuilder'

describe('FunnelBuilder', () => {
  afterEach(cleanup)

  it('rejects fewer than two steps and empty step values', () => {
    const onSubmit = vi.fn()
    render(<FunnelBuilder onSubmit={onSubmit} />)

    fireEvent.click(screen.getByRole('button', { name: 'Save funnel' }))
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Add at least two steps.',
    )
    expect(onSubmit).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: 'Add step' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save funnel' }))
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Every step needs a value.',
    )
    expect(onSubmit).not.toHaveBeenCalled()
  })

  it('loads steps when a saved funnel arrives', () => {
    const onSubmit = vi.fn()
    const { rerender } = render(<FunnelBuilder onSubmit={onSubmit} />)

    rerender(
      <FunnelBuilder
        initialSteps={[
          { type: 'page', match: 'exact', value: '/' },
          { type: 'event', match: 'prefix', value: 'signup' },
        ]}
        onSubmit={onSubmit}
      />,
    )

    expect(screen.getByDisplayValue('/')).toBeVisible()
    expect(screen.getByDisplayValue('signup')).toBeVisible()
  })

  it('repairs invalid saved conditions and clears them on a switch to page', () => {
    const onSubmit = vi.fn()
    const event = { type: 'event', match: 'exact', value: 'signup', prop_key: 'plan', prop_value: 'pro' } as const
    render(<FunnelBuilder initialSteps={[
      { ...event, type: 'page', value: '/' },
      event,
      { ...event, prop_value: undefined },
      event,
    ]} onSubmit={onSubmit} />)

    fireEvent.change(screen.getByLabelText('Step 2 type'), { target: { value: 'page' } })
    fireEvent.change(screen.getByLabelText('Step 2'), { target: { value: '/thanks' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save funnel' }))
    expect(onSubmit).toHaveBeenCalledWith([
      { type: 'page', match: 'exact', value: '/' },
      { type: 'page', match: 'exact', value: '/thanks' },
      { type: 'event', match: 'exact', value: 'signup' },
      event,
    ])
  })
})
