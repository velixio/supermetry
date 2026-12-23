import '@testing-library/jest-dom/vitest'

import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'
import { InfoTip } from './InfoTip'

afterEach(() => { cleanup(); vi.restoreAllMocks() })

// jsdom has no layout, so the tip counts as scrolled out of view and is invisible.
const tip = ['tooltip', { hidden: true }] as const

describe('InfoTip', () => {
  it('shows its text on tap and names the trigger', async () => {
    render(<TooltipProvider><InfoTip label="About bounce rate">Visits with one pageview.</InfoTip></TooltipProvider>)
    const trigger = screen.getByRole('button', { name: 'About bounce rate' })
    expect(screen.queryByRole(...tip)).toBeNull()
    fireEvent.click(trigger)
    expect(await screen.findByRole(...tip)).toHaveTextContent('Visits with one pageview.')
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
    await screen.findByRole(...tip)
    return trigger
  }

  it('stays open while the page scrolls to the keyboard focus, and closes on Escape', async () => {
    await focus(true)
    fireEvent.scroll(document)
    expect(screen.getByRole(...tip)).toBeInTheDocument()
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(screen.queryByRole(...tip)).toBeNull()
  })

  it('closes on blur after a scroll', async () => {
    const trigger = await focus(true)
    fireEvent.scroll(document)
    act(() => trigger.blur())
    expect(screen.queryByRole(...tip)).toBeNull()
  })

  it('closes on scroll without the keyboard focus', async () => {
    await focus(false)
    fireEvent.scroll(document)
    expect(screen.queryByRole(...tip)).toBeNull()
  })

  // The type of the click differs from that of the press in WebKit, and is missing in some browsers.
  it.each([
    ['mouse', 'mouse', true], ['mouse', undefined, true],
    ['touch', 'touch', false], ['touch', 'mouse', false], ['touch', undefined, false],
  ])('a press with the %s (click type %s) on an open tip leaves it open: %s', async (pressType, pointerType, stays) => {
    render(<InfoTip label="About bounce rate">Visits with one pageview.</InfoTip>)
    const trigger = screen.getByRole('button', { name: 'About bounce rate' })
    const click = () => {
      fireEvent(trigger, Object.assign(new MouseEvent('pointerdown', { bubbles: true, cancelable: true }), { pointerType: pressType }))
      fireEvent(document, new MouseEvent('pointerup', { bubbles: true }))
      act(() => trigger.focus()) // on a touch screen the focus moves after the finger is up
      fireEvent(trigger, Object.assign(new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1 }), { pointerType }))
    }
    click()
    expect(await screen.findByRole(...tip)).toBeInTheDocument()
    click()
    expect(screen.queryAllByRole(...tip)).toHaveLength(stays ? 1 : 0)
  })
})
