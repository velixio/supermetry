import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup } from '@testing-library/react'

import { JourneyFlow } from './JourneyFlow'
import { JourneyControls } from './JourneyControls'

afterEach(cleanup)

describe('JourneyFlow', () => {
  it('renders sankey-ready nodes, links, exits, and the other bucket accessibly', () => {
    render(
      <JourneyFlow
        nodes={[
          { step: 1, path: '/', visitors: 10 },
          { step: 2, path: '/pricing', visitors: 6 },
          { step: 2, path: 'Other', visitors: 2 },
          { step: 2, path: 'Exit', visitors: 2 },
        ]}
        links={[
          { from_step: 1, from_path: '/', to_path: '/pricing', visitors: 6 },
          { from_step: 1, from_path: '/', to_path: 'Other', visitors: 2 },
          { from_step: 1, from_path: '/', to_path: 'Exit', visitors: 2 },
        ]}
      />,
    )

    expect(screen.getByRole('group', { name: 'User journey path flow' })).toBeVisible()
    const summary = screen.getByText('Journey links')
    expect(summary).toBeVisible()
    expect(summary.closest('details')).not.toHaveAttribute('open')
    fireEvent.click(summary)
    const table = screen.getByRole('table', { name: 'Journey links' })
    expect(table).toBeVisible()
    expect(screen.getByRole('columnheader', { name: 'Step' })).toBeVisible()
    expect(screen.getByRole('row', { name: '1 → 2 / → /pricing 6' })).toBeVisible()
    expect(table).toHaveTextContent('/ → /pricing')
    expect(table).toHaveTextContent('/ → Other')
    expect(table).toHaveTextContent('/ → Exit')
  })

  it('keeps even the smallest page and exit links visible', () => {
    const nodes = [
      { step: 0, path: '/', visitors: 102 },
      { step: 1, path: '/shop', visitors: 100 },
      { step: 1, path: '/cart', visitors: 1 },
      { step: 1, path: 'Exit', visitors: 1 },
    ]
    const links = nodes.slice(1).map(({ path, visitors }) => ({ from_step: 0, from_path: '/', to_path: path, visitors }))
    const { container } = render(<JourneyFlow nodes={nodes} links={links} />)
    const [, page, exit] = container.querySelectorAll('path')
    expect(Number(page.getAttribute('stroke-opacity'))).toBeGreaterThanOrEqual(0.35)
    expect(Number(exit.getAttribute('stroke-opacity'))).toBeGreaterThanOrEqual(0.2)
  })

  it('distinguishes the same path and count at different steps', () => {
    render(<JourneyFlow nodes={[1, 3].map((step) => ({ step, path: '/shop', visitors: 6 }))} links={[]} />)
    for (const step of [1, 3]) {
      expect(screen.getByRole('group', { name: `Step ${step}, /shop: 6 visitors` })).toBeVisible()
    }
  })

  it('separates branches in page order and highlights both sides of the focused page', () => {
    const { container } = render(
      <JourneyFlow
        nodes={[
          { step: 0, path: '/', visitors: 100 },
          { step: 1, path: 'exit', visitors: 10 },
          { step: 1, path: '/shop', visitors: 90 },
          { step: 2, path: '/cart', visitors: 80 },
          { step: 2, path: 'exit', visitors: 10 },
        ]}
        links={[
          { from_step: 0, from_path: '/', to_path: 'exit', visitors: 10 },
          { from_step: 0, from_path: '/', to_path: '/shop', visitors: 90 },
          { from_step: 1, from_path: '/shop', to_path: '/cart', visitors: 80 },
          { from_step: 1, from_path: '/shop', to_path: 'exit', visitors: 10 },
        ]}
      />,
    )

    const [leave, shop, cart, checkoutExit] = container.querySelectorAll('path')
    const startY = (path: SVGPathElement) => Number(path.getAttribute('d')!.split(' ')[2])
    const opacity = (path: SVGPathElement) => Number(path.getAttribute('stroke-opacity'))
    expect(startY(shop)).toBeLessThan(startY(leave))
    expect(Number(shop.getAttribute('stroke-width'))).toBeGreaterThan(Number(leave.getAttribute('stroke-width')))
    expect(opacity(shop)).toBeGreaterThan(opacity(leave))
    expect(opacity(leave)).toBeCloseTo(0.2 + 0.16 * (10 / 90))
    expect(shop).toHaveClass('stroke-chart-1')
    expect(leave).toHaveClass('stroke-muted-foreground')

    const page = screen.getByText('/shop').closest('g')!
    expect(page).toHaveAttribute('tabindex', '0')
    const initial = opacity(shop)
    fireEvent.focus(page)
    for (const path of [shop, cart, checkoutExit]) expect(opacity(path)).toBe(1)
    expect(opacity(leave)).toBeLessThan(opacity(checkoutExit))
    fireEvent.blur(page)
    expect(opacity(shop)).toBe(initial)
    fireEvent.mouseEnter(page)
    expect(opacity(shop)).toBe(1)
    fireEvent.mouseLeave(page)
    expect(opacity(shop)).toBe(initial)
  })

  it('fits incoming links inside the box even when many pages lead to the same page', () => {
    const pages = Array.from({ length: 10 }, (_, i) => ({ step: 0, path: `/page-${i}`, visitors: 10 }))
    const { container } = render(
      <JourneyFlow
        nodes={[...pages, { step: 1, path: '/shop', visitors: 100 }]}
        links={pages.map(({ path }) => ({ from_step: 0, from_path: path, to_path: '/shop', visitors: 10 }))}
      />,
    )

    const paths = container.querySelectorAll('path')
    expect(paths).toHaveLength(10)
    const box = screen.getByText('/shop').closest('g')!.querySelector('rect')!
    const top = Number(box.getAttribute('y'))
    let bottom = top
    for (const path of paths) {
      const y = Number(path.getAttribute('d')!.split(' ').at(-1))
      const half = Number(path.getAttribute('stroke-width')) / 2
      expect(y - half).toBeGreaterThanOrEqual(bottom - 0.001)
      bottom = y + half
    }
    expect(bottom).toBeLessThan(top + Number(box.getAttribute('height')))
  })

  it('counts one visitor in the singular', () => {
    render(<JourneyFlow nodes={[{ step: 0, path: '/', visitors: 1 }, { step: 1, path: 'exit', visitors: 12_000 }]} links={[]} />)
    expect(screen.getByText('1 visitor')).toBeInTheDocument()
    expect(screen.getByText('12K visitors')).toBeInTheDocument()
  })
})

describe('JourneyControls', () => {
  it('offers top pages for either direction and clamps steps to two through five', () => {
    const onChange = vi.fn()
    render(
      <JourneyControls
        direction="start"
        path=""
        steps={3}
        topPages={['/', '/pricing']}
        onChange={onChange}
      />,
    )

    fireEvent.change(screen.getByLabelText('Start page'), { target: { value: '/pricing' } })
    expect(onChange).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Apply' }))
    fireEvent.change(screen.getByLabelText('Journey direction'), { target: { value: 'end' } })
    fireEvent.change(screen.getByLabelText('Steps'), { target: { value: '5' } })

    expect(document.querySelector('datalist option[value="/pricing"]')).toBeInTheDocument()
    expect(onChange).toHaveBeenCalledWith({ direction: 'start', path: '/pricing', steps: 3 })
    expect(onChange).toHaveBeenCalledWith({ direction: 'end', path: '/pricing', steps: 3 })
    expect(onChange).toHaveBeenCalledWith({ direction: 'start', path: '/pricing', steps: 5 })
  })
})
