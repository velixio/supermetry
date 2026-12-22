import '@testing-library/jest-dom/vitest'

import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'
import { InfoTip } from './InfoTip'

afterEach(() => { cleanup(); vi.restoreAllMocks() })

describe('InfoTip', () => {
  it('shows its text on tap and names the trigger', async () => {
    render(<TooltipProvider><InfoTip label="About bounce rate">Visits with one pageview.</InfoTip></TooltipProvider>)
    const trigger = screen.getByRole('button', { name: 'About bounce rate' })
    expect(screen.queryByRole('tooltip')).toBeNull()
    fireEvent.click(trigger)
    expect(await screen.findByRole('tooltip')).toHaveTextContent('Visits with one pageview.')
  })

  /** Focuses the button; jsdom does not know whether that was with the keyboard. */
  const focus = async (keyboard: boolean) => {
    render(<InfoTip label="About bounce rate">Visits with one pageview.</InfoTip>)
    const trigger = screen.getByRole('button', { name: 'About bounce rate' })
    const query = document.querySelector.bind(document)
    vi.spyOn(document, 'querySelector').mockImplementation((selector: string) => {
      if (!selector.includes(':focus-visible')) return query(selector)
      const found = query(selector.replace(':focus-visible', ':focus'))
      return keyboard ? found : null
    })
    act(() => trigger.focus())
    await screen.findByRole('tooltip')
    return trigger
  }

  it('stays open while the page scrolls to the keyboard focus, and closes on Escape', async () => {
    await focus(true)
    fireEvent.scroll(document)
    expect(screen.getByRole('tooltip')).toBeInTheDocument()
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(screen.queryByRole('tooltip')).toBeNull()
  })

  it('closes on blur after a scroll', async () => {
    const trigger = await focus(true)
    fireEvent.scroll(document)
    act(() => trigger.blur())
    expect(screen.queryByRole('tooltip')).toBeNull()
  })

  it('closes on scroll without the keyboard focus', async () => {
    await focus(false)
    fireEvent.scroll(document)
    expect(screen.queryByRole('tooltip')).toBeNull()
  })

  it.each([['mouse', true], ['touch', false]])('a click with the %s on an open tip leaves it open: %s', async (pointerType, stays) => {
    render(<InfoTip label="About bounce rate">Visits with one pageview.</InfoTip>)
    const trigger = screen.getByRole('button', { name: 'About bounce rate' })
    const click = () => {
      fireEvent(trigger, new MouseEvent('pointerdown', { bubbles: true, cancelable: true }))
      fireEvent(document, new MouseEvent('pointerup', { bubbles: true }))
      act(() => trigger.focus()) // on a touch screen the focus moves after the finger is up
      fireEvent(trigger, Object.assign(new MouseEvent('click', { bubbles: true, cancelable: true }), { pointerType }))
    }
    click()
    expect(await screen.findByRole('tooltip')).toBeInTheDocument()
    click()
    expect(screen.queryAllByRole('tooltip')).toHaveLength(stays ? 1 : 0)
  })
})
