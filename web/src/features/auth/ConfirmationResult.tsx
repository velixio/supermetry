import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'

import { Button } from '@/components/ui/button'
import { FieldError } from '@/components/ui/field'
import { en } from '@/messages/en'
import { sso } from '@/messages/sso'
import { uiFlows } from '@/messages/uiFlows'
import { uiFoundation } from '@/messages/uiFoundation'

import { AuthScreen } from './AuthScreen'
import { authProblemMessage, postPrivate } from './api'
import { finishWithCode, providerName, ssoErrorText } from './sso'
import type { SSOSearch } from './ssoSearch'
import { OutcomeMessage, SSOCodeForm } from './SSOParts'

export function ConfirmationResult({ outcome, name, submitCode = finishWithCode }: { outcome: SSOSearch; name: string; submitCode?: (code: string) => Promise<string> }) {
  const [state, setState] = useState<SSOSearch>(outcome)
  const t = sso.done
  const reason = state.sso_error
  return (
    <AuthScreen title={uiFoundation.reauth.title} description={state.sso === 'code' ? en.auth.totpDescription : providerName({ sso: { name } })}>
      {state.sso === 'code' ? <SSOCodeForm submit={submitCode} onDone={() => setState({ sso: 'confirmed' })} onEnded={(ended) => setState({ sso_error: ended })} />
        : reason ? <>
          <OutcomeMessage error>{ssoErrorText(reason, name)}</OutcomeMessage>
          {reason === 'needs_password' ? <SetPassword /> : <p className="text-sm">{t.failed}</p>}
        </>
          : <OutcomeMessage>{state.sso === 'confirmed' ? t.confirmed : t.failed}</OutcomeMessage>}
    </AuthScreen>
  )
}

/** The way out when the provider cannot confirm: a link for a first password, by email. */
function SetPassword() {
  const [pending, setPending] = useState(false)
  const [sent, setSent] = useState(false)
  const [error, setError] = useState('')
  const user = useQuery({
    queryKey: ['sso-done-user'],
    queryFn: async () => {
      const response = await fetch('/api/private/me', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
      if (!response.ok) return null
      const me = await response.json() as { user?: { email?: string } }
      return me.user?.email ?? null
    },
    retry: false,
  })
  const email = user.data
  if (!email) return null

  async function send(address: string) {
    setPending(true)
    setError('')
    try {
      const result = await postPrivate('/api/private/auth/password-reset', { email: address })
      if (result.ok) setSent(true)
      else setError(authProblemMessage(result.problem))
    } catch {
      setError(en.auth.networkError)
    } finally {
      setPending(false)
    }
  }

  return <>
    {error ? <FieldError>{error}</FieldError> : null}
    {sent ? <>
      <OutcomeMessage>{uiFlows.auth.forgotSent(email)}</OutcomeMessage>
      <p className="text-sm">{sso.done.afterPassword}</p>
      <p className="text-sm text-muted-foreground">{uiFlows.auth.forgotNoMail}</p>
    </> : <Button type="button" disabled={pending} onClick={() => void send(email)}>{pending ? uiFlows.auth.sendingLink : uiFlows.auth.sendLink}</Button>}
  </>
}
