import { useEffect, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { KeyRoundIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { FieldError } from '@/components/ui/field'
import { providerURL, ssoErrorText, ssoProblemText } from '@/features/auth/sso'
import type { SSOSearch } from '@/features/auth/ssoSearch'
import { OutcomeMessage, wrapButton } from '@/features/auth/SSOParts'
import { ApiProblem } from '@/lib/apiProblem'
import { useInstanceConfig } from '@/lib/instanceConfig'
import { useMe } from '@/lib/me'
import { isReauthRequired } from '@/lib/reauth'
import { useReauth } from '@/lib/useReauth'
import { sso as texts } from '@/messages/sso'

import { privateRequest } from './privateApi'

/** Account → Security: the connection of the account to the sign-in provider. Nothing without a provider. */
export function SSOCard({ sso: outcome, sso_error: reason, go = (url) => window.location.assign(url) }: SSOSearch & { go?: (url: string) => void }) {
  const t = texts.account
  const client = useQueryClient()
  const config = useInstanceConfig().data
  const me = useMe().data
  const user = me?.user
  const { withReauth, reauthDialog } = useReauth(undefined, { requireTotp: user?.totp_enabled })
  // The server tells the address only once. It stays in this component: not in a URL, storage or the query cache.
  const [address, setAddress] = useState<string | null | undefined>(outcome === 'connected' ? undefined : null)
  const asked = useRef(outcome !== 'connected')
  useEffect(() => {
    if (asked.current) return
    asked.current = true
    privateRequest<{ email?: string }>('POST', '/api/private/auth/oidc/connected', { body: {} })
      .then((answer) => setAddress(answer.email || null), () => setAddress(null))
  }, [])

  const connect = useMutation({
    mutationFn: () => withReauth(async () => providerURL(await privateRequest('POST', '/api/private/me/identity', { body: { next: '/app/account/security' } }))),
    onSuccess: (url) => go(url),
  })
  const disconnect = useMutation({
    mutationFn: () => withReauth(() => privateRequest('DELETE', '/api/private/me/identity')),
    onSettled: () => client.invalidateQueries({ queryKey: ['me'] }),
  })

  if (!config?.sso || user?.sso_linked === undefined) return null
  const name = config.sso.name
  const failure = connect.error ?? disconnect.error
  // Cancelling the confirmation is no failure.
  const error = !failure || isReauthRequired(failure) ? ''
    : failure instanceof ApiProblem && failure.code === 'sso_last_sign_in' ? t.noPassword(name)
      : failure instanceof ApiProblem && failure.code === 'password_signin_off' ? t.onlyWay(name)
        : ssoProblemText(failure, name)
  const acted = !connect.isIdle || !disconnect.isIdle
  const busy = connect.isPending || disconnect.isPending
  const { sso_linked: linked, password_set: hasPassword } = user

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2"><KeyRoundIcon data-icon="inline-start" />{t.title}</CardTitle>
        <CardDescription>{linked ? t.connected(name) : t.notConnected(name)}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3 empty:hidden">
        {reason && !acted ? <OutcomeMessage error>{ssoErrorText(reason, name, config.password_signin)}</OutcomeMessage> : null}
        {/* It waits for the address, so that one message says everything. */}
        {outcome === 'connected' && linked && address !== undefined && !acted
          ? <OutcomeMessage className="break-words">{address ? t.connectedAs(address, name) : t.connected(name)}</OutcomeMessage> : null}
        {disconnect.isSuccess && !linked ? <OutcomeMessage>{t.disconnected(name)}</OutcomeMessage> : null}
        {linked && config.password_signin ? <p className="text-sm text-muted-foreground">{t.onlyWay(name)}</p>
          : linked && hasPassword === false ? <p className="text-sm text-muted-foreground">{t.noPassword(name)}</p> : null}
        {error ? <FieldError>{error}</FieldError> : null}
      </CardContent>
      {/* The server refuses both while an administrator is signed in as this person. */}
      {me?.impersonated_by_email ? null : !linked ? (
        <CardFooter><Button type="button" className={wrapButton} disabled={busy} onClick={() => { disconnect.reset(); connect.mutate() }}>{t.connect(name)}</Button></CardFooter>
      ) : config.password_signin ? null : hasPassword === false ? (
        <CardFooter><Button asChild variant="outline"><Link to="/app/account/profile">{t.setPassword}</Link></Button></CardFooter>
      ) : (
        <CardFooter><Button type="button" variant="outline" className={wrapButton} disabled={busy} onClick={() => { connect.reset(); disconnect.mutate() }}>{t.disconnect(name)}</Button></CardFooter>
      )}
      {reauthDialog}
    </Card>
  )
}

/** After a new password: it does not end the connection, and the person may have expected that. */
export function StillConnectedNote() {
  const name = useInstanceConfig().data?.sso?.name
  const linked = useMe().data?.user.sso_linked
  if (!name || !linked) return null
  return <p role="status" className="text-sm">{texts.stillConnected(name)} <Link to="/app/account/security" className="font-medium underline underline-offset-4">{texts.checkConnection}</Link></p>
}
