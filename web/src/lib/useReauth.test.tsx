import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ApiProblem, apiProblem } from './apiProblem'
import { isReauthRequired } from './reauth'
import { useReauth } from './useReauth'

afterEach(cleanup)

const needsReauth = () => new ApiProblem(403, { code: 'reauth_required' })

function Harness({ run, submit }: { run: () => Promise<string>; submit: (v: { password: string; totp_code?: string }) => Promise<void> }) {
  const { withReauth, reauthDialog } = useReauth(submit)
  return (
    <>
      <button onClick={() => withReauth(run).then((v) => { document.title = v }, (e) => { document.title = `rejected:${(e as ApiProblem).code}` })}>Go</button>
      {reauthDialog}
    </>
  )
}

function Form({ run }: { run: () => Promise<string> }) {
  const { withReauth, reauthDialog } = useReauth(async () => {})
  const [busy, setBusy] = useState(false)
  return <>
    <button disabled={busy} onClick={() => { setBusy(true); void withReauth(run).catch(() => {}).finally(() => setTimeout(() => setBusy(false), 100)) }}>Save</button>
    {reauthDialog}
  </>
}

// Like a real click: the focus returns to the button when the dialog closes, and nothing goes on waiting for it.
function go() {
  const button = screen.getByRole('button', { name: 'Go' })
  button.focus()
  fireEvent.click(button)
}
async function cancel() {
  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Go' })).toHaveFocus())
}

describe('useReauth', () => {
  it.each(['Escape', 'Confirm'])('returns the focus to the button, which is disabled meanwhile, after %s', async (way) => {
    render(<Form run={vi.fn().mockRejectedValueOnce(needsReauth()).mockResolvedValue('done')} />)
    const button = screen.getByRole('button', { name: 'Save' })
    button.focus()
    fireEvent.click(button)
    const password = await screen.findByLabelText('Password')
    expect(button).toBeDisabled()
    if (way === 'Escape') fireEvent.keyDown(password, { key: 'Escape' })
    else {
      fireEvent.change(password, { target: { value: 'pw' } })
      fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    }
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await waitFor(() => expect(button).toHaveFocus())
  })

  it('detects the reauth code', () => {
    expect(isReauthRequired(needsReauth())).toBe(true)
    expect(isReauthRequired(new ApiProblem(403, { code: 'forbidden' }))).toBe(false)
  })

  it('opens the dialog on reauth_required and retries once after success', async () => {
    const run = vi.fn().mockRejectedValueOnce(needsReauth()).mockResolvedValueOnce('done')
    const submit = vi.fn().mockResolvedValue(undefined)
    render(<Harness run={run} submit={submit} />)
    go()
    fireEvent.change(await screen.findByLabelText('Password'), { target: { value: 'hunter2' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    await waitFor(() => expect(document.title).toBe('done'))
    expect(submit).toHaveBeenCalledWith({ password: 'hunter2' })
    expect(run).toHaveBeenCalledTimes(2)
  })

  it('shows an error and keeps the dialog open on a wrong password; cancel rejects with the original error', async () => {
    const run = vi.fn().mockRejectedValue(needsReauth())
    const submit = vi.fn().mockRejectedValue(new ApiProblem(401, {}))
    render(<Harness run={run} submit={submit} />)
    go()
    fireEvent.change(await screen.findByLabelText('Password'), { target: { value: 'nope' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(document.title).toBe('rejected:reauth_required'))
    expect(run).toHaveBeenCalledTimes(1)
  })

  it.each([['Authentication code', '123 456', '123456'], ['Recovery code', ' ABCD EFGH\t2345 ', 'ABCDEFGH2345']])('asks for the second factor when the server requires it: %s', async (label, typed, sent) => {
    const run = vi.fn().mockRejectedValueOnce(needsReauth()).mockResolvedValueOnce('ok')
    const submit = vi.fn().mockRejectedValueOnce(new ApiProblem(401, { code: 'totp_required' })).mockResolvedValueOnce(undefined)
    render(<Harness run={run} submit={submit} />)
    go()
    fireEvent.change(await screen.findByLabelText('Password'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    // The focus moves right after the field appears.
    const code = await screen.findByLabelText('Authentication code')
    await waitFor(() => expect(code).toHaveFocus())
    expect(screen.queryByRole('alert')).toBeNull()
    if (label === 'Recovery code') fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    fireEvent.change(screen.getByLabelText(label), { target: { value: typed } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    await waitFor(() => expect(document.title).toBe('ok'))
    expect(submit).toHaveBeenLastCalledWith({ password: 'pw', totp_code: sent })
  })

  it('drops the error of the last code after a change to a recovery code', async () => {
    const submit = vi.fn().mockRejectedValueOnce(new ApiProblem(401, { code: 'totp_required' })).mockRejectedValue(new ApiProblem(401, {}))
    render(<Harness run={vi.fn().mockRejectedValue(needsReauth())} submit={submit} />)
    go()
    fireEvent.change(await screen.findByLabelText('Password'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    fireEvent.change(await screen.findByLabelText('Authentication code'), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.getByLabelText('Password')).toHaveValue('pw')
    await cancel()
  })

  it.each([
    ['the second factor is locked', '840', { code: 'second_factor_locked' }, 'Too many wrong codes. Try again in 14 minutes.'],
    ['to wait after too many passwords', '60', { detail: 'retry after the indicated delay' }, 'Too many attempts. Try again in 1 minute.'],
  ])('says how long %s', async (_, seconds, body, message) => {
    const locked = apiProblem(new Response(null, { status: 429, headers: { 'Retry-After': seconds } }), body)
    render(<Harness run={vi.fn().mockRejectedValue(needsReauth())} submit={vi.fn().mockRejectedValue(locked)} />)
    go()
    fireEvent.change(await screen.findByLabelText('Password'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(message)
    await cancel()
  })
})
