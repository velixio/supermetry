import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { SecondFactorField, secondFactorCode } from './SecondFactorField'

afterEach(cleanup)

function renderForm(props: Parameters<typeof SecondFactorField>[0] = {}) {
  const sent = vi.fn()
  render(
    <form onSubmit={(event) => { event.preventDefault(); sent(secondFactorCode(event.currentTarget)) }}>
      <SecondFactorField {...props} />
      <button>Send</button>
    </form>,
  )
  return { sent, send: () => fireEvent.click(screen.getByRole('button', { name: 'Send' })) }
}
const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } })

describe('SecondFactorField', () => {
  it('asks for six digits with the phone keyboard and ignores spaces', () => {
    const { sent, send } = renderForm()
    const field = screen.getByLabelText('Authentication code')
    expect(field).toHaveAttribute('inputmode', 'numeric')
    expect(field).toHaveAttribute('autocomplete', 'one-time-code')
    expect(field).toHaveAccessibleDescription('Six-digit code from your authenticator app. Each code works once.')
    expect(field).not.toHaveFocus()
    type('Authentication code', ' 123 456 ')
    send()
    expect(sent).toHaveBeenCalledExactlyOnceWith('123456')
  })

  it('switches to a recovery code and back, moving the focus and dropping the old value', () => {
    const { sent, send } = renderForm()
    type('Authentication code', '123')
    fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    const recovery = screen.getByLabelText('Recovery code')
    expect(recovery).toHaveFocus()
    expect(recovery).toHaveValue('')
    expect(recovery).toHaveAttribute('inputmode', 'text')
    expect(recovery).toHaveAccessibleDescription('One of the recovery codes you saved. Each code works once.')
    type('Recovery code', ' Ab3_recovery-code\t')
    send()
    expect(sent).toHaveBeenCalledExactlyOnceWith('Ab3_recovery-code')

    fireEvent.click(screen.getByRole('button', { name: 'Use a code from your app' }))
    expect(screen.getByLabelText('Authentication code')).toHaveFocus()
    expect(screen.getByLabelText('Authentication code')).toHaveValue('')
  })

  it('tells the form about a change of the kind of code', () => {
    const onSwitch = vi.fn()
    renderForm({ onSwitch })
    type('Authentication code', '123')
    expect(onSwitch).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    fireEvent.click(screen.getByRole('button', { name: 'Use a code from your app' }))
    expect(onSwitch).toHaveBeenCalledTimes(2)
  })

  it.each(['', '   ', '12345', '1234567', 'recovery'])('explains that %j is not an app code', (value) => {
    const { sent, send } = renderForm()
    type('Authentication code', value)
    send()
    expect(sent).not.toHaveBeenCalled()
    const field = screen.getByLabelText('Authentication code')
    expect(screen.getByRole('alert')).toHaveTextContent('Enter the six-digit code from your authenticator app.')
    expect(field).toHaveFocus()
    expect(field).toHaveAttribute('aria-invalid', 'true')
    expect(field).toHaveAccessibleDescription(/^Six-digit code from your authenticator app\. Each code works once\. Enter the six-digit code/)
    type('Authentication code', '123456')
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('explains that a recovery code of only spaces is missing', () => {
    const { sent, send } = renderForm()
    fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    type('Recovery code', '   ')
    send()
    expect(sent).not.toHaveBeenCalled()
    expect(screen.getByRole('alert')).toHaveTextContent('Enter one of your recovery codes.')
  })

  it('may stay empty when it is optional, but not hold only spaces', () => {
    const { sent, send } = renderForm({ required: false, note: 'Only with two-factor.' })
    expect(screen.getByLabelText('Authentication code')).toHaveAccessibleDescription('Six-digit code from your authenticator app. Each code works once. Only with two-factor.')
    type('Authentication code', '  ')
    send()
    expect(sent).not.toHaveBeenCalled()
    type('Authentication code', '')
    send()
    expect(sent).toHaveBeenCalledExactlyOnceWith('')
  })
})
