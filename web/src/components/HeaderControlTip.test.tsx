import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { HeaderControlTip } from './HeaderControlTip'

afterEach(cleanup)

type Size = { shown?: boolean; scrollWidth?: number; scrollHeight?: number }

/** jsdom lays nothing out: the label is 100 by 20 pixels, and its text needs the given size. */
function mount({ shown = true, scrollWidth = 100, scrollHeight = 20 }: Size) {
  render(<HeaderControlTip label="Page is /pricing"><button type="button"><span data-control-label>Page is /pricing</span></button></HeaderControlTip>)
  const label = screen.getByText('Page is /pricing')
  label.getClientRects = () => (shown ? [new DOMRect()] : []) as unknown as DOMRectList
  for (const [name, value] of Object.entries({ clientWidth: 100, clientHeight: 20, scrollWidth, scrollHeight })) Object.defineProperty(label, name, { value })
  fireEvent.focus(screen.getByRole('button'))
}

describe('HeaderControlTip', () => {
  it('has no tooltip while the whole label is in sight', () => {
    mount({ scrollHeight: 24 })
    expect(screen.queryByRole('tooltip')).toBeNull()
  })

  it.each<[string, Size]>([['hidden', { shown: false }], ['cut off at the side', { scrollWidth: 140 }], ['cut off after its last line', { scrollHeight: 40 }]])('has one while the label is %s', async (_, size) => {
    mount(size)
    expect(await screen.findByRole('tooltip')).toHaveTextContent('Page is /pricing')
  })
})
