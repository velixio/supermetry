import { type FormEvent, useEffect, useRef, useState } from 'react'
import { Link } from '@tanstack/react-router'
import { LoaderCircleIcon } from 'lucide-react'

import { SecondFactorField, secondFactorCode } from '@/components/SecondFactorField'
import { Button } from '@/components/ui/button'
import { Field, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import type { Theme } from '@/lib/theme'
import { en } from '@/messages/en'
import { uiFlows } from '@/messages/uiFlows'
import { AuthScreen } from './AuthScreen'
import type { AuthConfig, LoginCredentials, LoginResult, SignupMode } from './api'
import { authProblemMessage } from './api'
import { safeAuthNext } from './navigation'
import { finishWithCode, providerName, ssoErrorText, startHref } from './sso'
import { OrSeparator, OutcomeMessage, SSOCodeForm, wrapButton } from './SSOParts'
import { sso as ssoTexts } from '@/messages/sso'
import { pagesReportMisc } from '@/messages/pagesReportMisc'

export type LoginNotice = 'reset' | 'invite' | 'impersonation' | 'setup'

const noticeText = (notice: LoginNotice) =>
  notice === 'reset' ? uiFlows.auth.resetDone : notice === 'invite' ? uiFlows.auth.inviteDone : notice === 'setup' ? uiFlows.auth.setupDone : uiFlows.auth.impersonationEnded

export function LoginForm({ theme, login, next, onSuccess, signup, notice, sso, passwordSignIn, settingsLate = false, codeAfterProvider = false, providerError, submitCode = finishWithCode, onProvider }: {
  theme?: Theme
  login: (credentials: LoginCredentials) => Promise<LoginResult>
  next: string
  onSuccess: (next: string) => void
  signup?: SignupMode
  /** A neutral message carried over from the page that sent the user here. */
  notice?: LoginNotice
  /** The sign-in provider, if the server has one. */
  sso?: AuthConfig['sso']
  passwordSignIn?: AuthConfig['password_signin']
  /** The form was there before these settings: it stays as it is, and what they add goes below it. */
  settingsLate?: boolean
  /** Back from the provider, and only the second factor is missing. */
  codeAfterProvider?: boolean
  /** Back from the provider with the reason of a failure. */
  providerError?: string
  submitCode?: (code: string) => Promise<string>
  /** Called when the person goes on to the provider. */
  onProvider?: () => void
}) {
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [needsTOTP, setNeedsTOTP] = useState(false)
  const [pending, setPending] = useState(false)
  const [error, setError] = useState('')
  const [codeStep, setCodeStep] = useState(codeAfterProvider)
  const [reason, setReason] = useState(providerError)
  const [asAdministrator, setAsAdministrator] = useState(false)
  const emailInput = useRef<HTMLInputElement>(null)
  const name = providerName({ sso })
  // Without a provider in the settings there is no other way in than the form.
  const passwordOff = sso ? passwordSignIn : undefined
  const showForm = !passwordOff || asAdministrator || settingsLate

  useEffect(() => { if (asAdministrator) emailInput.current?.focus() }, [asAdministrator])

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const code = secondFactorCode(event.currentTarget)
    setPending(true)
    setError('')
    setReason(undefined)
    try {
      const result = await login({ email, password, ...(needsTOTP ? { totp_code: code } : {}) })
      if (result.ok) onSuccess(safeAuthNext(next))
      else if ((result.problem?.type ?? result.type)?.endsWith('totp-required')) setNeedsTOTP(true)
      else if (result.problem?.code === 'password_signin_off') setError(ssoTexts.passwordOff(name))
      else setError(result.type?.endsWith('/password-policy') ? en.auth.passwordPolicy : authProblemMessage(result.problem))
    } catch (reason) { setError(reason instanceof TypeError ? en.auth.networkError : en.auth.serverError) }
    finally { setPending(false) }
  }

  if (codeStep) return <AuthScreen theme={theme} tagline={en.auth.signInDescription} title={en.auth.signInHeading} description={en.auth.totpDescription}>
    <SSOCodeForm submit={submitCode} onDone={(target) => onSuccess(safeAuthNext(target || next))} onEnded={(ended) => { setCodeStep(false); setReason(ended) }} />
    <p className="text-sm"><a href={`/login?next=${encodeURIComponent(safeAuthNext(next))}`} className="font-medium underline underline-offset-4">{uiFlows.auth.backToSignIn}</a></p>
  </AuthScreen>

  const goOn = sso && !needsTOTP ? <Button asChild className={wrapButton} variant={showForm ? 'outline' : 'default'}><a href={startHref(safeAuthNext(next))} onClick={onProvider}>{ssoTexts.continueWith(name)}</a></Button> : null
  return <AuthScreen theme={theme} tagline={en.auth.signInDescription} keepPlace={settingsLate} title={en.auth.signInHeading} description={needsTOTP ? en.auth.totpDescription : passwordOff && !settingsLate ? ssoTexts.onlyProvider(name) : undefined}>
    {reason ? <OutcomeMessage error>{ssoErrorText(reason, name, passwordOff)}</OutcomeMessage> : null}
    {notice && !error && !reason ? <p role="status" className="rounded-lg bg-muted/40 p-3 text-sm">
      {notice === 'reset' && passwordOff ? ssoTexts.passwordSaved(name) : noticeText(notice)}{notice === 'reset' && sso ? ` ${ssoTexts.mayBeConnected(name)}` : null}
    </p> : null}
    {goOn && !settingsLate ? <>{goOn}{showForm ? <OrSeparator /> : null}</> : null}
    {passwordOff === 'administrators' && !needsTOTP && !settingsLate ? <p className="text-sm text-muted-foreground">{ssoTexts.administrators(name)}</p> : null}
    {showForm ? <form onSubmit={submit}><FieldGroup>
      {!needsTOTP ? <>
        <Field><FieldLabel htmlFor="email">{en.auth.email}</FieldLabel><Input ref={emailInput} id="email" name="email" type="email" autoComplete="email" spellCheck={false} autoCapitalize="none" required value={email} onChange={(event) => setEmail(event.target.value)} /></Field>
        <Field><div className="flex items-center justify-between gap-2"><FieldLabel htmlFor="password">{en.auth.password}</FieldLabel><Link to="/forgot" className="text-sm text-muted-foreground underline-offset-4 hover:text-foreground hover:underline">{uiFlows.auth.forgotLink}</Link></div><Input id="password" name="password" type="password" autoComplete="current-password" required value={password} onChange={(event) => setPassword(event.target.value)} /></Field>
      </> : <SecondFactorField autoFocus onSwitch={() => setError('')} />}
      {error ? <FieldError>{error}</FieldError> : null}
      <Button type="submit" disabled={pending}>{pending ? <LoaderCircleIcon data-icon="inline-start" /> : null}{needsTOTP ? pending ? en.auth.verifying : en.auth.verify : pending ? en.auth.signingIn : en.auth.signIn}</Button>
    </FieldGroup></form> : null}
    {goOn && settingsLate ? <>
      {/* No "or" where the form is no way in for anybody. */}
      {passwordOff === 'off' ? null : <OrSeparator />}
      {passwordOff ? <p className="text-sm text-muted-foreground">{passwordOff === 'administrators' ? ssoTexts.administrators(name) : ssoTexts.passwordOff(name)}</p> : null}
      {goOn}
    </> : null}
    {passwordOff === 'administrators' && !showForm ? <Button type="button" variant="ghost" className={wrapButton} onClick={() => setAsAdministrator(true)}>{ssoTexts.asAdministrator}</Button> : null}
    {signup === 'open' && !passwordOff ? <p className="text-sm text-muted-foreground">{pagesReportMisc.auth.signupPrompt} <Link to="/signup">{pagesReportMisc.auth.signupLink}</Link></p> : null}
  </AuthScreen>
}
