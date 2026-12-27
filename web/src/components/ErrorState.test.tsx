import '@testing-library/jest-dom/vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { useState, type ReactNode } from 'react'
import { afterEach, expect, it, vi } from 'vitest'

import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'

import { ErrorState } from './ErrorState'

const wait = (ms: number) => act(() => new Promise((resolve) => setTimeout(resolve, ms)))
// The press ends the watch over the focus that a test leaves behind.
afterEach(() => { vi.restoreAllMocks(); cleanup(); fireEvent.pointerDown(document.body) })

/** Fails until Retry, or until the other button loads it without Retry having the focus. */
function Part({ name }: { name: string }) {
  const [failed, setFailed] = useState(true)
  return <>{failed ? <ErrorState detail={`${name} failed`} onRetry={() => setFailed(false)} /> : <p>{name} is there</p>}<button onClick={() => setFailed(false)}>Load {name}</button></>
}
const Panel = ({ name }: { name: string }) => <Card><CardHeader><CardTitle>{name}</CardTitle></CardHeader><CardContent><Part name={name} /></CardContent></Card>
const page = (children: ReactNode, title = true) => render(<main>{title ? <h1>Dashboard</h1> : null}<button>Other</button>{children}</main>)
const retry = (index = 0) => {
  const button = screen.getAllByRole('button', { name: 'Retry' })[index]
  act(() => button.focus())
  fireEvent.click(button)
}
const heading = (name: string) => screen.getByRole('heading', { name })

it('goes to the heading of its card, not to that of another card', async () => {
  page(<><Panel name="Pages" /><Panel name="Sources" /></>)
  retry(1)
  await waitFor(() => expect(heading('Sources')).toHaveFocus())
  expect(screen.getByText('Pages failed')).toBeInTheDocument()
  retry()
  await waitFor(() => expect(heading('Pages')).toHaveFocus())
})

it('goes to a card that has only a name', async () => {
  page(<Card aria-label="Revenue"><Part name="Revenue" /></Card>)
  retry()
  const card = screen.getByRole('region', { name: 'Revenue' })
  await waitFor(() => expect(card).toHaveFocus())
  // Not left behind: a click on the text of the card would focus all of it.
  act(() => screen.getByRole('button', { name: 'Other' }).focus())
  expect(card).not.toHaveAttribute('tabindex')
})

it('keeps the tab stop of a card that has one', async () => {
  page(<Card aria-label="Revenue" tabIndex={0}><Part name="Revenue" /></Card>)
  retry()
  const card = screen.getByRole('region', { name: 'Revenue' })
  await waitFor(() => expect(card).toHaveFocus())
  act(() => screen.getByRole('button', { name: 'Other' }).focus())
  expect(card).toHaveAttribute('tabindex', '0')
})

it.each([false, true])('goes to the title in a section around the whole page (with a heading after loading: %s)', async (withHeading) => {
  function Whole() {
    const [failed, setFailed] = useState(true)
    return <section aria-labelledby="title"><h1 id="title">Stars</h1>{failed ? <ErrorState onRetry={() => setFailed(false)} /> : withHeading ? <h2>Repositories</h2> : <p>None</p>}</section>
  }
  page(<Whole />, false)
  retry()
  await waitFor(() => expect(heading('Stars')).toHaveFocus())
  expect(screen.getByRole('region', { name: 'Stars' })).not.toHaveAttribute('tabindex')
})

it('shows the heading of the card in the header while it has the focus out of view', async () => {
  // jsdom has no layout, so every heading counts as hidden here, and it does not know that the focus came by keyboard.
  const matches = Element.prototype.matches
  vi.spyOn(Element.prototype, 'matches').mockImplementation(function (this: Element, selector) {
    return selector === ':focus-visible' ? document.activeElement === this : matches.call(this, selector)
  })
  page(<Panel name="Pages" />)
  retry()
  await waitFor(() => expect(heading('Pages')).toHaveFocus())
  expect(document.querySelector('[data-slot="focused-title"]')).toHaveTextContent('Pages')
  act(() => screen.getByRole('button', { name: 'Other' }).focus())
  expect(document.querySelector('[data-slot="focused-title"]')).toBeNull()
})

it('goes to the title of the page without a card, also beside a card inside an unnamed section', async () => {
  page(<section><Panel name="Pages" /><Part name="Chart" /></section>)
  retry(1)
  await waitFor(() => expect(heading('Dashboard')).toHaveFocus())
})

it('finds the heading again when the card draws it anew', async () => {
  function Redrawn() {
    const [step, setStep] = useState(0)
    return <Card>{step === 0 ? <ErrorState onRetry={() => setStep(1)} /> : <><h2 key={step}>Goals</h2><button onClick={() => setStep(2)}>Next</button></>}</Card>
  }
  page(<Redrawn />)
  retry()
  await waitFor(() => expect(heading('Goals')).toHaveFocus())
  fireEvent.click(screen.getByRole('button', { name: 'Next' }))
  expect(document.body).toHaveFocus()
  await waitFor(() => expect(heading('Goals')).toHaveFocus())
})

it('goes to the main part of a page without a title', async () => {
  page(<Part name="Chart" />, false)
  retry()
  await waitFor(() => expect(screen.getByRole('main')).toHaveFocus(), { timeout: 4000 })
})

it('stays in an open dialog', async () => {
  page(<Dialog open><DialogContent><DialogTitle>Report</DialogTitle><DialogDescription>Text</DialogDescription><Part name="Report" /></DialogContent></Dialog>)
  retry()
  await wait(500)
  expect(screen.getByRole('dialog')).toContainElement(document.activeElement as HTMLElement)
})

it('leaves the focus alone when the data comes without the button', async () => {
  page(<Panel name="Pages" />)
  const other = screen.getByRole('button', { name: 'Other' })
  act(() => other.focus())
  fireEvent.click(screen.getByRole('button', { name: 'Load Pages' }))
  await wait(500)
  expect(screen.getByText('Pages is there')).toBeInTheDocument()
  expect(other).toHaveFocus()
})

it('gives nothing the focus when nothing had it', async () => {
  page(<Panel name="Pages" />)
  fireEvent.click(screen.getByRole('button', { name: 'Load Pages' }))
  await wait(500)
  expect(document.body).toHaveFocus()
})

it('says that details are no longer kept without the look of a failure, and offers no second try', () => {
  const { container } = render(<ErrorState detail="Details from Jan 5, 2026." error={{ available_from: '2026-01-05' }} onRetry={() => undefined} level="page" />)
  expect(screen.getByRole('status')).toHaveTextContent('Details from Jan 5, 2026.')
  expect(screen.queryByRole('button')).not.toBeInTheDocument()
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  expect(container.querySelector('.text-destructive')).toBeNull()
  cleanup()
  render(<ErrorState detail="down" error={new Error('down')} onRetry={() => undefined} />)
  expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument()
})
