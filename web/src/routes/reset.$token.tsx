import { useState } from 'react'
import { createFileRoute, Link } from '@tanstack/react-router'

import { Button } from '@/components/ui/button'
import { en } from '@/messages/en'
import { uiFlows } from '@/messages/uiFlows'

import { AuthScreen } from '@/features/auth/AuthScreen'
import { ResetPasswordForm } from '@/features/auth/ResetPasswordForm'
import { createAuthConfigApi, inTime, postPrivate } from '@/features/auth/api'
import { OutcomeMessage } from '@/features/auth/SSOParts'
import { sso } from '@/messages/sso'

export const Route = createFileRoute('/reset/$token')({
  // setup=1 marks the first-password link of a newly created account.
  validateSearch: (search: Record<string, unknown>): { setup?: boolean } =>
    ({ setup: search.setup === 1 || search.setup === '1' || search.setup === true || undefined }),
  component: ResetRoute,
})

/** The provider's name if the account that just signed in is connected there; the new password did not change that. */
export async function connectedProvider(): Promise<string | undefined> {
  try {
    const response = await fetch('/api/private/me', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
    if (!response.ok) return undefined
    const me = await response.json() as { user?: { sso_linked?: boolean } }
    return me.user?.sso_linked ? (await inTime(createAuthConfigApi()()))?.sso?.name : undefined
  } catch {
    return undefined
  }
}

function ResetRoute() {
  const { token } = Route.useParams()
  const { setup } = Route.useSearch()
  const navigate = Route.useNavigate()
  const [connected, setConnected] = useState('')
  if (connected) return <StillConnected name={connected} />
  return (
    <ResetPasswordForm
      setup={setup === true}
      submit={(password) => postPrivate('/api/private/auth/password-reset/confirm', { token, password, sign_in: true })}
      onDone={async (signedIn) => {
        if (!signedIn) return navigate({ to: '/login', search: { notice: 'reset' }, replace: true })
        const name = await connectedProvider()
        if (name) setConnected(name)
        else await navigate({ to: '/app', replace: true })
      }}
    />
  )
}

function StillConnected({ name }: { name: string }) {
  return (
    <AuthScreen title={en.auth.resetHeading} description={uiFlows.account.passwordChanged}>
      <OutcomeMessage>{sso.stillConnected(name)}</OutcomeMessage>
      <Button asChild><Link to="/app" replace>{sso.confirm.continue}</Link></Button>
      <Button asChild variant="outline"><Link to="/app/account/security" replace>{sso.checkConnection}</Link></Button>
    </AuthScreen>
  )
}
