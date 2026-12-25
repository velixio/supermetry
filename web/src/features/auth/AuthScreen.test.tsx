import { cleanup, fireEvent, render } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { AuthScreen } from './AuthScreen'

afterEach(() => { cleanup(); vi.restoreAllMocks() })

it('keeps its place while a keyboard opens, and finds a new one when the phone is turned', () => {
  let top = 200
  // What centering gives, which applies only without the margin.
  vi.spyOn(HTMLElement.prototype, 'offsetTop', 'get').mockImplementation(function (this: HTMLElement) { return this.style.marginTop ? parseFloat(this.style.marginTop) : top })
  const { container, unmount } = render(<AuthScreen keepPlace title="Sign in" description="">form</AuthScreen>)
  const section = container.querySelector('section')!
  const resize = (width: number) => { vi.stubGlobal('innerWidth', width); fireEvent(window, new Event('resize')) }
  try {
    expect(section.style.marginTop).toBe('200px')
    top = 40
    resize(window.innerWidth)
    expect(section.style.marginTop).toBe('200px')
    resize(window.innerWidth + 400)
    expect(section.style.marginTop).toBe('40px')
    unmount()
    top = 10
    resize(window.innerWidth + 400)
    expect(section.style.marginTop).toBe('40px')
  } finally { vi.unstubAllGlobals() }
})
