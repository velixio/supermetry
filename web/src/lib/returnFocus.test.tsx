import '@testing-library/jest-dom/vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { useState, type ReactNode } from 'react'
import { afterEach, expect, it, vi } from 'vitest'

import { ConfirmDangerDialog } from '@/components/ConfirmDangerDialog'
import { AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogTitle } from '@/components/ui/alert-dialog'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Sheet, SheetContent, SheetDescription, SheetTitle } from '@/components/ui/sheet'
import { keepFocus, keepFocusInCard, pageChanged } from '@/lib/returnFocus'
import { useReauth } from '@/lib/useReauth'

afterEach(async () => { cleanup(); await settled(); act(() => (document.activeElement as HTMLElement | null)?.blur()); fireEvent.click(document.body); fireEvent.pointerDown(document.body) })

const button = (name: string) => screen.getByRole('button', { name })
const settled = () => act(() => new Promise((resolve) => setTimeout(resolve, 20)))
const escape = () => fireEvent.keyDown(document.activeElement ?? document.body, { key: 'Escape' })
/** Like a browser: a click focuses the button first. */
const press = (element: HTMLElement) => { act(() => element.focus()); fireEvent.click(element) }

function Example({ kind = 'dialog', start = false, gone = false }: { kind?: 'dialog' | 'alert' | 'sheet'; start?: boolean; gone?: boolean }) {
  const [open, setOpen] = useState(start)
  const [removed, setRemoved] = useState(false)
  const change = (next: boolean) => { setOpen(next); if (!next && gone) setRemoved(true) }
  return (
    <main>
      <h1>Page</h1>
      <button>Other</button>
      {removed ? null : <button onClick={() => setOpen(true)}>Open</button>}
      {kind === 'dialog' ? <Dialog open={open} onOpenChange={change}><DialogContent><DialogTitle>Box</DialogTitle><DialogDescription>Text</DialogDescription><input aria-label="Name" autoFocus /></DialogContent></Dialog> : null}
      {kind === 'alert' ? <AlertDialog open={open} onOpenChange={change}><AlertDialogContent><AlertDialogTitle>Box</AlertDialogTitle><AlertDialogDescription>Text</AlertDialogDescription><AlertDialogCancel>Cancel</AlertDialogCancel></AlertDialogContent></AlertDialog> : null}
      {kind === 'sheet' ? <Sheet open={open} onOpenChange={change}><SheetContent><SheetTitle>Box</SheetTitle><SheetDescription>Text</SheetDescription></SheetContent></Sheet> : null}
    </main>
  )
}

it.each(['dialog', 'alert', 'sheet'] as const)('returns to the button that opened the %s, also a second time', async (kind) => {
  render(<Example kind={kind} />)
  for (let round = 0; round < 2; round++) {
    press(button('Open'))
    await waitFor(() => expect(screen.getByText('Open')).not.toHaveFocus())
    escape()
    await waitFor(() => expect(button('Open')).toHaveFocus())
  }
})

it('returns to a clicked button that the browser did not focus', async () => {
  render(<Example />)
  act(() => button('Other').focus())
  act(() => button('Other').blur())
  fireEvent.click(button('Open'))
  escape()
  await waitFor(() => expect(button('Open')).toHaveFocus())
})

it('returns to the field when Enter sent its form', async () => {
  function Page() {
    const [open, setOpen] = useState(false)
    return <><form onSubmit={(event) => { event.preventDefault(); setOpen(true) }}><input aria-label="Word" /><button type="submit">Send</button></form><Dialog open={open} onOpenChange={setOpen}><DialogContent><DialogTitle>Box</DialogTitle><DialogDescription>Text</DialogDescription></DialogContent></Dialog></>
  }
  render(<Page />)
  act(() => screen.getByLabelText('Word').focus())
  // What a browser does for Enter.
  fireEvent.click(button('Send'))
  await screen.findByRole('dialog')
  escape()
  await waitFor(() => expect(screen.getByLabelText('Word')).toHaveFocus())
})

it('goes to the title when the button is gone', async () => {
  render(<Example gone />)
  press(button('Open'))
  escape()
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Page' })).toHaveFocus())
})

it('goes to the title when the button is disabled', async () => {
  render(<Example />)
  press(button('Open'))
  screen.getByText('Open').setAttribute('disabled', '')
  escape()
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Page' })).toHaveFocus())
})

it('waits for a button that is enabled again only a while after the dialog has closed', async () => {
  render(<Example />)
  press(button('Open'))
  const opener = screen.getByText('Open')
  opener.setAttribute('disabled', '')
  escape()
  await act(() => new Promise((resolve) => setTimeout(resolve, 200)))
  expect(screen.getByRole('heading', { name: 'Page' })).not.toHaveFocus()
  opener.removeAttribute('disabled')
  await waitFor(() => expect(opener).toHaveFocus())
})

it('leaves the focus alone after a press with the mouse while it waits for the button', async () => {
  render(<Example />)
  press(button('Open'))
  const opener = screen.getByText('Open')
  opener.setAttribute('disabled', '')
  escape()
  await act(() => new Promise((resolve) => setTimeout(resolve, 100)))
  fireEvent.pointerDown(document.body)
  opener.removeAttribute('disabled')
  await act(() => new Promise((resolve) => setTimeout(resolve, 1_000)))
  expect(document.body).toHaveFocus()
})

it('goes to the first heading of a page without a title', async () => {
  render(<Example gone />)
  screen.getByText('Page').outerHTML = '<h3>Part</h3>'
  press(button('Open'))
  escape()
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Part' })).toHaveFocus())
})

it('follows to the title of the next page when the action leads there', async () => {
  function Site() {
    const [page, setPage] = useState('start')
    const content = page === 'start'
      ? <div key="a"><h1>Start</h1><Dialog open onOpenChange={() => setPage('wait')}><DialogContent><DialogTitle>Box</DialogTitle><DialogDescription>Text</DialogDescription></DialogContent></Dialog></div>
      : page === 'wait' ? <div key="b"><h1>Start</h1><button onClick={() => setPage('load')}>Go</button></div>
        : page === 'load' ? <div key="c"><button onClick={() => setPage('next')}>Loaded</button></div> : <div key="d"><h1>Next</h1></div>
    return <main>{content}</main>
  }
  render(<Site />)
  escape()
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Start' })).toHaveFocus())
  fireEvent.click(button('Go'))
  await settled()
  expect(document.body).toHaveFocus()
  fireEvent.click(button('Loaded'))
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Next' })).toHaveFocus())
})

function List({ fails = false }: { fails?: boolean }) {
  const [open, setOpen] = useState(false)
  const [state, setState] = useState<'there' | 'busy' | 'gone'>('there')
  const remove = () => { setOpen(false); setState('busy'); setTimeout(() => setState(fails ? 'there' : 'gone'), 300) }
  return (
    <main>
      <h1>Page</h1>
      <input aria-label="Search" />
      {state === 'gone' ? null : <button disabled={state === 'busy' && fails} onClick={() => setOpen(true)}>Delete</button>}
      <AlertDialog open={open} onOpenChange={setOpen}><AlertDialogContent><AlertDialogTitle>Sure?</AlertDialogTitle><AlertDialogDescription>Text</AlertDialogDescription><button onClick={remove}>Yes</button></AlertDialogContent></AlertDialog>
    </main>
  )
}
const confirmDelete = async () => { press(button('Delete')); await screen.findByRole('alertdialog'); press(button('Yes')) }

it('goes to the title when the row with the button goes only after the dialog has closed', async () => {
  render(<List />)
  await confirmDelete()
  await waitFor(() => expect(button('Delete')).toHaveFocus())
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Page' })).toHaveFocus())
})

it('leaves the focus alone when the person has moved it before the row goes', async () => {
  render(<List />)
  await confirmDelete()
  await waitFor(() => expect(button('Delete')).toHaveFocus())
  act(() => screen.getByLabelText('Search').focus())
  await waitFor(() => expect(screen.queryByText('Delete')).toBeNull())
  await act(() => new Promise((resolve) => setTimeout(resolve, 250)))
  expect(screen.getByLabelText('Search')).toHaveFocus()
})

it('stays off the title after a press elsewhere on the page', async () => {
  render(<List />)
  await confirmDelete()
  await waitFor(() => expect(button('Delete')).toHaveFocus())
  fireEvent.pointerDown(document.body)
  await waitFor(() => expect(screen.queryByText('Delete')).toBeNull())
  await act(() => new Promise((resolve) => setTimeout(resolve, 250)))
  expect(document.body).toHaveFocus()
})

it('leaves the focus in the controls of the browser: after Tab out of the page, and while the window is without focus', async () => {
  const wait = () => act(() => new Promise((resolve) => setTimeout(resolve, 350)))
  render(<Example />)
  press(button('Open'))
  await waitFor(() => expect(screen.getByLabelText('Name')).toHaveFocus())
  escape()
  await waitFor(() => expect(button('Open')).toHaveFocus())
  const change = () => screen.getByRole('main').append(document.createElement('p'))
  // What a browser does for Tab on the last control.
  fireEvent.keyDown(button('Open'), { key: 'Tab' })
  act(() => button('Open').blur())
  await settled()
  change()
  await wait()
  expect(document.body).toHaveFocus()

  press(button('Open'))
  await waitFor(() => expect(screen.getByLabelText('Name')).toHaveFocus())
  escape()
  await waitFor(() => expect(button('Open')).toHaveFocus())
  const hasFocus = vi.spyOn(document, 'hasFocus').mockReturnValue(false)
  act(() => button('Open').blur())
  change()
  await wait()
  expect(document.body).toHaveFocus()
  hasFocus.mockRestore()
  fireEvent.focus(window)
  await waitFor(() => expect(button('Open')).toHaveFocus())
})

it('takes two short losses of the focus for two, not for one that lasts', async () => {
  vi.useFakeTimers()
  try {
    render(<main><h1>Page</h1><button>Other</button></main>)
    keepFocus()
    const focus = button('Other')
    // Lost at the first look, 100 ms after the start, and back a moment later.
    act(() => vi.advanceTimersByTime(110))
    act(() => focus.focus())
    act(() => vi.advanceTimersByTime(80))
    // A dialog has just closed at the second look and gives the focus back itself.
    act(() => focus.blur())
    act(() => vi.advanceTimersByTime(20))
    expect(document.body).toHaveFocus()
    // Nobody does, so in the end the title gets it.
    act(() => vi.advanceTimersByTime(150))
    expect(screen.getByRole('heading', { name: 'Page' })).toHaveFocus()
  } finally {
    vi.useRealTimers()
  }
})

it('gives the focus back to a button inside the dialog when its request has failed', async () => {
  function Page() {
    const [busy, setBusy] = useState(false)
    return <Dialog open><DialogContent><DialogTitle>Box</DialogTitle><DialogDescription>Text</DialogDescription><button disabled={busy} onClick={() => { setBusy(true); setTimeout(() => setBusy(false), 200) }}>Send</button></DialogContent></Dialog>
  }
  render(<Page />)
  press(button('Send'))
  await waitFor(() => expect(screen.getByRole('dialog')).toHaveFocus())
  await waitFor(() => expect(button('Send')).toHaveFocus())
})

it('goes to the title of a new page only if the focus is lost, and not on the first load', async () => {
  const wait = () => act(() => new Promise((resolve) => setTimeout(resolve, 250)))
  const view = render(<main><h1>One</h1></main>)
  fireEvent.keyDown(document.body, { key: 'a' })
  pageChanged('/one')
  await wait()
  expect(document.body).toHaveFocus()
  view.rerender(<main><h1>Two</h1><a href="#x">Link</a></main>)
  act(() => screen.getByRole('link').focus())
  pageChanged('/two')
  await wait()
  expect(screen.getByRole('link')).toHaveFocus()
  view.rerender(<main><p>Loading</p></main>)
  pageChanged('/three')
  await wait()
  expect(document.body).toHaveFocus()
  view.rerender(<main><h1>Three</h1></main>)
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Three' })).toHaveFocus())
})

it('moves on from the first heading when the title comes later', async () => {
  const view = render(<main><h2>Loading</h2><Example start /></main>)
  view.container.querySelector('h1')!.remove()
  escape()
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Loading' })).toHaveFocus())
  view.container.querySelector('main')!.append(Object.assign(document.createElement('h1'), { textContent: 'Loaded' }))
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Loaded' })).toHaveFocus())
})

it('goes to the title without scrolling when the dialog is open from the start', async () => {
  render(<Example start />)
  const focus = vi.spyOn(screen.getByText('Page'), 'focus')
  escape()
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Page' })).toHaveFocus())
  expect(focus).toHaveBeenCalledExactlyOnceWith({ preventScroll: true })
})

it('leaves the focus where someone else has put it', async () => {
  function Page() {
    const [open, setOpen] = useState(false)
    return <><button onClick={() => setOpen(true)}>Open</button><input aria-label="Next" /><Dialog open={open} onOpenChange={setOpen}><DialogContent><DialogTitle>Box</DialogTitle><DialogDescription>Text</DialogDescription><button onClick={() => setOpen(false)}>Go</button></DialogContent></Dialog></>
  }
  render(<Page />)
  press(button('Open'))
  press(button('Go'))
  act(() => screen.getByLabelText('Next').focus())
  await settled()
  expect(screen.getByLabelText('Next')).toHaveFocus()
})

it('returns to the button of the menu whose item opened the dialog, also past a trigger that cannot take the focus', async () => {
  function Page() {
    const [open, setOpen] = useState(false)
    return (
      <>
        <h1>Page</h1>
        <DropdownMenu>
          <DropdownMenuTrigger>Actions</DropdownMenuTrigger>
          <DropdownMenuContent><DropdownMenuItem onSelect={() => setOpen(true)}>Delete</DropdownMenuItem></DropdownMenuContent>
        </DropdownMenu>
        <ConfirmDangerDialog trigger={<span hidden />} open={open} onOpenChange={setOpen} title="Sure?" description="Text" confirmLabel="Yes" onConfirm={() => undefined} />
      </>
    )
  }
  render(<Page />)
  act(() => button('Actions').focus())
  fireEvent.keyDown(button('Actions'), { key: 'Enter' })
  fireEvent.click(await screen.findByRole('menuitem', { name: 'Delete' }))
  await screen.findByRole('alertdialog')
  escape()
  await waitFor(() => expect(button('Actions')).toHaveFocus())
})

/** A dialog with a protected action, as in the API key wizard. */
function Wizard({ finish = false }: { finish?: boolean }) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [sent, setSent] = useState(false)
  const { withReauth, reauthDialog } = useReauth()
  const send = async () => {
    setBusy(true)
    await withReauth(() => Promise.reject(new Error('again'))).catch(() => undefined)
    if (finish) setSent(true)
    else setBusy(false)
  }
  return (
    <>
      <h1>Page</h1>
      <button onClick={() => setOpen(true)}>Open</button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent>
          <DialogTitle>Box</DialogTitle><DialogDescription>Text</DialogDescription>
          {sent ? <p>Sent</p> : <button disabled={busy} onClick={() => void send()}>{busy ? 'Sending' : 'Send'}</button>}
        </DialogContent>
      </Dialog>
      {reauthDialog}
    </>
  )
}
vi.mock('@/lib/reauth', async (original) => ({ ...(await original<typeof import('@/lib/reauth')>()), isReauthRequired: () => true }))

it('returns from the password dialog to the button of the dialog below, which was disabled while it was open', async () => {
  render(<Wizard />)
  press(button('Open'))
  press(button('Send'))
  await waitFor(() => expect(screen.getByLabelText('Password')).toHaveFocus())
  await settled()
  escape()
  await waitFor(() => expect(button('Send')).toHaveFocus())
  escape()
  await waitFor(() => expect(button('Open')).toHaveFocus())
})

it('stays in the dialog below when its button is gone', async () => {
  render(<Wizard finish />)
  press(button('Open'))
  press(button('Send'))
  await waitFor(() => expect(screen.getByLabelText('Password')).toHaveFocus())
  await settled()
  escape()
  await screen.findByText('Sent')
  await waitFor(() => expect(screen.getByRole('dialog', { name: 'Box' })).toHaveFocus())
  escape()
  await waitFor(() => expect(button('Open')).toHaveFocus())
})

it('returns past a dialog that is replaced by the next one', async () => {
  function Page() {
    const [step, setStep] = useState(0)
    const box = (n: number, inside: ReactNode) => <Dialog open={step === n} onOpenChange={() => setStep(0)}><DialogContent><DialogTitle>Box {n}</DialogTitle><DialogDescription>Text</DialogDescription>{inside}</DialogContent></Dialog>
    return <><h1>Page</h1><button onClick={() => setStep(1)}>Open</button>{box(1, <button onClick={() => setStep(2)}>Next</button>)}{box(2, <button>Last</button>)}</>
  }
  render(<Page />)
  press(button('Open'))
  press(button('Next'))
  await screen.findByRole('dialog', { name: 'Box 2' })
  await settled()
  escape()
  await waitFor(() => expect(button('Open')).toHaveFocus())
})

it('keeps a card that has the focus focusable while the window loses the focus', async () => {
  render(<main><h1>Page</h1><section aria-label="Card"><p>Text</p><button>Retry</button></section></main>)
  const card = screen.getByRole('region', { name: 'Card' })
  act(() => button('Retry').focus())
  keepFocusInCard(button('Retry'))
  button('Retry').remove()
  await waitFor(() => expect(card).toHaveFocus())
  // What a browser does when the person goes to another window: the card stays the active element.
  fireEvent.blur(card)
  expect(card).toHaveAttribute('tabindex', '-1')
  // Later the focus really goes elsewhere.
  act(() => card.blur())
  expect(card).not.toHaveAttribute('tabindex')
})
