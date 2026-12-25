import { type FormEvent, useState } from 'react'
import { Link } from '@tanstack/react-router'
import { LoaderCircleIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { activeLocale } from '@/lib/i18n/intl'
import { en } from '@/messages/en'
import { sso as ssoTexts } from '@/messages/sso'
import { uiFlows } from '@/messages/uiFlows'

import { AuthScreen } from './AuthScreen'
import { PasswordInput } from './PasswordInput'
import { authProblemMessage, type AuthConfig, type LoginResult } from './api'
import { providerName, ssoProblemText } from './sso'
import { OrSeparator, wrapButton } from './SSOParts'

export type InvitationPreview = {
  org_name: string
  org_slug: string
  email: string
  role: 'owner' | 'admin' | 'editor' | 'viewer'
  invited_by: string
  expires_at: string
  account_exists: boolean
}

export type SignedInUser = { email: string } | null

function formatExpiry(value: string): string {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString(activeLocale(), { dateStyle: 'medium', timeStyle: 'short' })
}

export function InvitationPage({ token, preview, previewFailed, loading, user, sso, passwordOff = false, settingsLate = false, acceptAtProvider, accept, signIn, onJoined, onNeedsSignIn, onSignOut }: {
  token: string
  preview: InvitationPreview | null | undefined
  previewFailed: boolean
  loading: boolean
  user: SignedInUser
  /** The sign-in provider, if the server has one. */
  sso?: AuthConfig['sso']
  /** New accounts sign in through the provider only. */
  passwordOff?: boolean
  /** The form was there before these settings: it stays as it is, and what they add goes below it. */
  settingsLate?: boolean
  acceptAtProvider?: () => Promise<void>
  accept: (body: Record<string, string>) => Promise<LoginResult>
  signIn: (email: string, password: string) => Promise<LoginResult>
  onJoined: (orgSlug?: string) => void
  onNeedsSignIn: () => void
  onSignOut: () => void
}) {
  const [pending, setPending] = useState(false)
  const [error, setError] = useState('')
  const [providerError, setProviderError] = useState('')

  if (loading) {
    return <AuthScreen title={en.auth.invitationHeading} description={uiFlows.auth.loadingInvitation}><p role="status" className="text-sm text-muted-foreground">{uiFlows.auth.loadingInvitation}</p></AuthScreen>
  }
  if (previewFailed && !preview) {
    return (
      <AuthScreen title={en.auth.invitationHeading} description={en.auth.invitationDescription}>
        <p role="alert" className="text-sm text-destructive">{en.auth.serverError}</p>
        <Button type="button" variant="outline" onClick={() => window.location.reload()}>{uiFlows.common.retry}</Button>
      </AuthScreen>
    )
  }
  if (!preview) {
    return (
      <AuthScreen title={en.auth.invitationHeading} description={en.auth.invitationDescription}>
        <p role="alert" className="text-sm">{uiFlows.auth.inviteInvalid}</p>
        <Link to="/login" className="text-sm font-medium underline underline-offset-4">{uiFlows.auth.backToSignIn}</Link>
      </AuthScreen>
    )
  }

  const invited = preview.email.toLowerCase()
  const description = preview.invited_by ? uiFlows.auth.invitedBy(preview.invited_by, preview.org_name) : uiFlows.auth.invitedTo(preview.org_name)
  const details = (
    <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 rounded-lg bg-muted/30 p-3 text-sm">
      <dt className="text-muted-foreground">{en.auth.email}</dt><dd className="break-all">{preview.email}</dd>
      <dt className="text-muted-foreground">{uiFlows.auth.role}</dt><dd>{uiFlows.auth.roles[preview.role] ?? preview.role}</dd>
      <dd className="col-span-2 text-xs text-muted-foreground">{uiFlows.auth.expires(formatExpiry(preview.expires_at))}</dd>
    </dl>
  )

  async function run(operation: () => Promise<void>) {
    if (pending) return
    setPending(true)
    setError('')
    setProviderError('')
    try {
      await operation()
    } catch {
      setError(en.auth.networkError)
    } finally {
      setPending(false)
    }
  }

  const failed = (result: LoginResult) =>
    setError(result.problem?.code === 'password_signin_off' ? ssoTexts.passwordOff(providerName({ sso }))
      : result.type?.endsWith('password-policy') ? en.auth.passwordPolicy : authProblemMessage(result.problem))

  if (user) {
    if (user.email.toLowerCase() !== invited) {
      return (
        <AuthScreen title={uiFlows.auth.joinHeading(preview.org_name)} description={description}>
          {details}
          <p role="alert" className="text-sm">{uiFlows.auth.wrongAccount(user.email, preview.email)}</p>
          <Button type="button" variant="outline" onClick={onSignOut}>{uiFlows.auth.signOut}</Button>
        </AuthScreen>
      )
    }
    return (
      <AuthScreen title={uiFlows.auth.joinHeading(preview.org_name)} description={description}>
        {details}
        {error ? <FieldError>{error}</FieldError> : null}
        <Button
          type="button"
          disabled={pending}
          onClick={() => void run(async () => {
            const result = await accept({})
            if (result.ok) onJoined(preview.org_slug)
            else failed(result)
          })}
        >
          {pending ? <LoaderCircleIcon data-icon="inline-start" className="animate-spin" /> : null}
          {pending ? uiFlows.auth.joining : uiFlows.auth.joinAs(user.email)}
        </Button>
      </AuthScreen>
    )
  }

  if (preview.account_exists) {
    return (
      <AuthScreen title={uiFlows.auth.joinHeading(preview.org_name)} description={description}>
        {details}
        <p className="text-sm">{uiFlows.auth.accountExists(preview.email)}</p>
        <Button asChild>
          <Link to="/login" search={{ next: `/invite/${encodeURIComponent(token)}` }}>{uiFlows.auth.signInToAccept}</Link>
        </Button>
      </AuthScreen>
    )
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    const name = String(form.get('name') ?? '')
    const password = String(form.get('password') ?? '')
    await run(async () => {
      const result = await accept({ name, password })
      if (!result.ok) {
        failed(result)
        return
      }
      // The new account exists now; sign in with the password just chosen.
      try {
        const login = await signIn(preview!.email, password)
        if (login.ok) {
          onJoined(preview!.org_slug)
          return
        }
      } catch {
        // Fall through to the sign-in page.
      }
      onNeedsSignIn()
    })
  }

  const showForm = !passwordOff || settingsLate
  const atProvider = sso && acceptAtProvider ? <>
        <p id="invite-provider-hint" className="text-sm">{ssoTexts.invitedAddress(sso.name, preview.email)}</p>
        {providerError ? <FieldError>{providerError}</FieldError> : null}
        <Button
          type="button"
          variant={showForm ? 'outline' : 'default'}
          className={wrapButton}
          disabled={pending}
          aria-describedby="invite-provider-hint"
          onClick={() => void run(() => acceptAtProvider().catch((reason: unknown) => setProviderError(ssoProblemText(reason, sso.name))))}
        >
          {ssoTexts.continueWith(sso.name)}
        </Button>
      </> : null

  return (
    <AuthScreen keepPlace={settingsLate} title={uiFlows.auth.joinHeading(preview.org_name)} description={description}>
      {details}
      {atProvider && !settingsLate ? <>{atProvider}{showForm ? <OrSeparator /> : null}</> : null}
      {showForm ? <form onSubmit={(event) => void submit(event)}>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="name">{en.auth.name}</FieldLabel>
            <Input id="name" name="name" autoComplete="name" required />
          </Field>
          <Field data-invalid={Boolean(error) || undefined}>
            <FieldLabel htmlFor="password">{en.auth.password}</FieldLabel>
            <PasswordInput
              id="password"
              name="password"
              autoComplete="new-password"
              minLength={6}
              required
              aria-invalid={Boolean(error) || undefined}
              aria-describedby={error ? 'invite-hint invite-error' : 'invite-hint'}
            />
            <FieldDescription id="invite-hint">{en.auth.passwordPolicy}</FieldDescription>
          </Field>
          {error ? <FieldError id="invite-error">{error}</FieldError> : null}
          <Button type="submit" disabled={pending}>
            {pending ? <LoaderCircleIcon data-icon="inline-start" className="animate-spin" /> : null}
            {pending ? uiFlows.auth.accepting : en.auth.acceptInvitation}
          </Button>
        </FieldGroup>
      </form> : null}
      {atProvider && settingsLate ? <>
        {passwordOff && sso ? <p className="text-sm text-muted-foreground">{ssoTexts.passwordOff(sso.name)}</p> : <OrSeparator />}
        {atProvider}
      </> : null}
    </AuthScreen>
  )
}
