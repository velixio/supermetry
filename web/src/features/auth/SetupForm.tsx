import { type FormEvent, useState } from 'react'
import { Link } from '@tanstack/react-router'

import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { en } from '@/messages/en'
import { routePagesAuth } from '@/messages/routePagesAuth'

import { AuthScreen } from './AuthScreen'
import { authResultMessage, postPrivate } from './api'
import { fetchNeedsSetupHelp } from './setupStatus'

export function SetupForm({ token }: { token: string }) {
  const [message, setMessage] = useState('')
  const [linkHelp, setLinkHelp] = useState(false)

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    let signedIn = false
    const result = await authResultMessage(async () => {
      const answer = await postPrivate('/api/private/setup', {
        token,
        email: String(form.get('email') ?? ''),
        name: String(form.get('name') ?? ''),
        password: String(form.get('password') ?? ''),
        org_name: String(form.get('org_name') ?? ''),
      })
      signedIn = answer.signedIn === true
      return answer
    })
    setMessage(result)
    if (result === en.auth.success) window.location.assign(signedIn ? '/app' : '/login?notice=setup')
    // A link from before the last restart: say where the current one is.
    setLinkHelp(result === en.auth.invalidToken && await fetchNeedsSetupHelp())
  }

  return (
    <AuthScreen title={en.auth.setupHeading} description={en.auth.setupDescription}>
      <form onSubmit={submit}>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="name">{en.auth.name}</FieldLabel>
            <Input id="name" name="name" autoComplete="name" required />
          </Field>
          <Field>
            <FieldLabel htmlFor="email">{en.auth.email}</FieldLabel>
            <Input id="email" name="email" type="email" autoComplete="email" required />
          </Field>
          <Field>
            <FieldLabel htmlFor="org_name">{en.auth.organizationName}</FieldLabel>
            <Input id="org_name" name="org_name" required />
          </Field>
          <Field>
            <FieldLabel htmlFor="password">{en.auth.password}</FieldLabel>
			<Input id="password" name="password" type="password" minLength={6} required />
			<FieldDescription>{en.auth.passwordPolicy}</FieldDescription>
          </Field>
          {message ? message === en.auth.success ? <p role="status" className="text-sm text-muted-foreground">{message}</p> : <FieldError>{message}</FieldError> : null}
          {linkHelp ? <p className="text-sm"><Link to="/login" className="underline underline-offset-4">{routePagesAuth.setupHelp.findLink}</Link></p> : null}
          <Button type="submit">{en.auth.completeSetup}</Button>
        </FieldGroup>
      </form>
    </AuthScreen>
  )
}
