import '@testing-library/jest-dom/vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { RevenueCurrencySettings } from './SettingsPages'

const site = {
  id: 1,
  public_id: 'site-public',
  name: 'Store',
  allowed_hosts: ['example.test'],
  timezone: 'UTC',
  retention_days: 30,
  profiles_enabled: false,
}

describe('RevenueCurrencySettings', () => {
  afterEach(cleanup)

  it('does not require a currency and says that the choice is permanent', () => {
    render(<RevenueCurrencySettings role="owner" site={{ ...site, revenue_currency_state: 'unconfigured' }} />)
    expect(screen.getByLabelText('Revenue currency (optional)')).not.toBeRequired()
    fireEvent.click(screen.getByRole('button', { name: 'About Revenue currency (optional)' }))
    expect(screen.getAllByText(/Permanent once chosen/i).length).toBeGreaterThan(0)
  })

  it('renders the configured currency as locked', () => {
    render(<RevenueCurrencySettings role="admin" site={{ ...site, revenue_currency: 'EUR', revenue_currency_state: 'configured' }} />)
    expect(screen.getByDisplayValue('EUR')).toHaveAttribute('readonly')
    fireEvent.click(screen.getByRole('button', { name: 'About Revenue currency' }))
    expect(screen.getAllByText(/permanent for the project/i).length).toBeGreaterThan(0)
  })

  it('explains conflict without blocking ordinary analytics', () => {
    render(<RevenueCurrencySettings role="owner" site={{ ...site, revenue_currency_state: 'conflict' }} />)
    expect(screen.getByRole('alert')).toHaveTextContent(/other analytics are unaffected/i)
    expect(screen.queryByRole('textbox')).not.toBeInTheDocument()
  })
})
