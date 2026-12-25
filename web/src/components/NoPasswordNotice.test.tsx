import '@testing-library/jest-dom/vitest'

import type { ReactElement } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { NoPasswordNotice } from '@/components/NoPasswordNotice'
import { ReauthDialog } from '@/components/ReauthDialog'
import { DeleteOrgDialog } from '@/features/lifecycle/DeleteOrgDialog'
import { AccountSecurityPage } from '@/features/settings/AccountSecurityPage'
import { AccountProfilePage } from '@/features/settings/AccountProfilePage'
import { DataPurgeCard } from '@/features/sites/DataPurgeCard'

vi.mock('@/features/sites/purgeApi', () => ({ listPurges: async () => ({ data: [] }), createPurge: vi.fn() }))

afterEach(cleanup)

function show(ui: ReactElement, passwordSet: boolean | undefined, linked?: boolean, passwordSignIn?: 'off' | 'administrators') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['me'], { user: { id: 1, name: 'A', email: 'a@example.test', totp_enabled: true, password_set: passwordSet, sso_linked: linked }, memberships: [] })
  client.setQueryData(['auth-config'], { signup: 'invite', setup_required: false, homepage_url: '', password_signin: passwordSignIn })
  return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}

it('gives the careful advice when the settings of the server do not come', () => {
  vi.useFakeTimers()
  vi.stubGlobal('fetch', () => new Promise(() => {}))
  try {
    render(<QueryClientProvider client={new QueryClient()}><NoPasswordNotice /></QueryClientProvider>)
    expect(screen.queryByRole('note')).toBeNull()
    act(() => { vi.advanceTimersByTime(2_000) })
    expect(screen.getByRole('note')).toHaveTextContent(/^Your account has no password.*Do not sign out.*Ask an administrator/)
  } finally {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  }
})

it('describes the dialog that asks for a password', () => {
  show(<ReauthDialog open onSubmit={async () => {}} onCancel={() => {}} />, false)
  expect(screen.getByRole('dialog')).toHaveAccessibleDescription(/^Your account has no password/)
})

const noop = () => {}
// open brings up the dialog, if there is one; the names are those of the buttons that send the request.
const places: { name: string; ui: ReactElement; open?: string; buttons: string[]; notices: number }[] = [
  { name: 'reauth dialog', ui: <ReauthDialog open requireTotp onSubmit={async () => {}} onCancel={noop} />, buttons: ['Confirm'], notices: 1 },
  { name: 'delete organization', ui: <DeleteOrgDialog orgId={1} orgName="Acme" hasNonDemoSites totpEnabled navigate={noop} />, open: 'Delete organization', buttons: ['Confirm deletion'], notices: 1 },
  { name: 'purge', ui: <DataPurgeCard orgId={1} siteId={1} />, buttons: ['Delete matching traffic'], notices: 1 },
  { name: 'account page', ui: <AccountProfilePage name="A" email="a@example.test" totpEnabled onDeleted={noop} />, buttons: ['Send confirmation', 'Change password', 'Delete account'], notices: 3 },
  { name: 'set up two-factor', ui: <AccountSecurityPage totpEnabled={false} />, open: 'Set up authenticator', buttons: ['Continue'], notices: 1 },
  { name: 'turn two-factor off', ui: <AccountSecurityPage totpEnabled />, open: 'Disable authenticator', buttons: ['Disable 2FA'], notices: 1 },
  { name: 'recovery codes', ui: <AccountSecurityPage totpEnabled />, open: 'Regenerate recovery codes', buttons: ['Regenerate codes'], notices: 1 },
]

describe('an account without a password', () => {
  for (const place of places) {
    const openIt = () => { if (place.open) fireEvent.click(screen.getByRole('button', { name: place.open })) }
    it(`is told what to do instead: ${place.name}`, () => {
      show(place.ui, false)
      openIt()
      expect(screen.getAllByText(/^Your account has no password.*choose “Forgot password\?”.*supermetry user reset-password --email/)).toHaveLength(place.notices)
      expect(document.querySelector('input[type="password"], input[name="totp_code"]')).toBeNull()
      for (const name of place.buttons) expect(screen.queryByRole('button', { name })).toBeNull()
    })
    it(`is not told to sign out where a password lets nobody in: ${place.name}`, () => {
      show(place.ui, false, false, 'off')
      openIt()
      expect(screen.getAllByText(/^Your account has no password.*Do not sign out.*Ask an administrator/)).toHaveLength(place.notices)
      expect(screen.queryByText(/Forgot password/)).toBeNull()
    })
    // undefined: an older server does not send the field.
    for (const passwordSet of [true, undefined]) {
      it(`has a password (${passwordSet}): ${place.name}`, () => {
        show(place.ui, passwordSet)
        openIt()
        expect(screen.queryByText(/^Your account has no password/)).toBeNull()
        expect(document.querySelector('input[type="password"]')).not.toBeNull()
        for (const name of place.buttons) expect(screen.getByRole('button', { name })).toBeInTheDocument()
      })
    }
    it(`confirms at the provider instead, once connected: ${place.name}`, () => {
      show(place.ui, false, true)
      openIt()
      expect(screen.queryByText(/^Your account has no password/)).toBeNull()
      expect(document.querySelector('input[autocomplete="current-password"], input[name="totp_code"]')).toBeNull()
      const buttons = place.name === 'reauth dialog' ? ['Confirm at SSO'] : place.buttons.map((name) => name === 'Change password' ? 'Set password' : name)
      for (const name of buttons) expect(screen.getByRole('button', { name })).toBeEnabled()
    })
  }
})
