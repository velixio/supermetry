import '@testing-library/jest-dom/vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { useState, type ReactNode } from 'react'
import { afterEach, expect, it } from 'vitest'

import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'

import { ErrorState } from './ErrorState'

const wait = (ms: number) => act(() => new Promise((resolve) => setTimeout(resolve, ms)))
// The press ends the watch over the focus that a test leaves behind.
afterEach(() => { cleanup(); fireEvent.pointerDown(document.body) })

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
  await waitFor(() => expect(screen.getByRole('region', { name: 'Revenue' })).toHaveFocus())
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
