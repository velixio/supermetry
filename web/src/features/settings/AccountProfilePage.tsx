import { pagesSettings } from '@/messages/pagesSettings'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { type FormEvent, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent,
  AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { NoPasswordNotice, useProof } from '@/components/NoPasswordNotice'
import { SecondFactorField, secondFactorCode } from '@/components/SecondFactorField'
import { ActionSelect } from '@/components/ActionSelect'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { LabelTip } from './LabelTip'
import { PasswordInput } from '@/features/auth/PasswordInput'
import type { UserPreferences } from '@/lib/me'
import { activeLocaleCode, languageWordInEnglish, localeOptionLabel, manifest, pickerLocales, type LocaleCode } from '@/lib/i18n'
import { en } from '@/messages/en'
import { privateRequest } from './privateApi'
import { useSaveLocalePreference } from './useSaveLocalePreference'
import { uiAccount } from '@/messages/uiAccount'
import { uiFlows } from '@/messages/uiFlows'
import { useReauth } from '@/lib/useReauth'
import { StillConnectedNote } from './SSOCard'

type Method = 'PATCH' | 'POST' | 'DELETE'
type Request = (method: Method, path: string, body: Record<string, unknown>) => Promise<unknown>


const errorText = (error: unknown) => (error instanceof Error ? error.message : en.auth.serverError)

/** One request per form, so each card shows its own pending state, error and confirmation. */
function useFormRequest(request: Request, onSuccess?: (variables: { method: Method; path: string; body: Record<string, unknown> }) => void) {
  const [done, setDone] = useState(false)
  const mutation = useMutation({
    mutationFn: (variables: { method: Method; path: string; body: Record<string, unknown> }) => request(variables.method, variables.path, variables.body),
    onMutate: () => setDone(false),
    onSuccess: (_, variables) => {
      setDone(true)
      onSuccess?.(variables)
    },
  })
  return { ...mutation, done }
}

function Status({ children }: { children: string }) {
  return <p role="status" className="text-sm text-muted-foreground">{children}</p>
}

const fields = (event: FormEvent<HTMLFormElement>, names: string[]) => {
  const data = new FormData(event.currentTarget)
  return Object.fromEntries(names.map((field) => [field, String(data.get(field) ?? '')]))
}

export function AccountProfilePage({ name, email, totpEnabled, preferences, request = (method, path, body) => privateRequest(method, path, { body }), onDeleted }: {
  name: string; email: string; totpEnabled: boolean; preferences?: UserPreferences; request?: Request; onDeleted: () => void
}) {
  const queryClient = useQueryClient()
  const proof = useProof()
  const hasPassword = proof === 'password'
  const { withReauth, reauthDialog } = useReauth()
  const confirmed: Request = (method, path, body) => withReauth(() => request(method, path, body))
  const [deleteBody, setDeleteBody] = useState<Record<string, unknown> | null>(null)
  const localeSave = useSaveLocalePreference(request)
  const refreshMe = () => void queryClient.invalidateQueries({ queryKey: ['me'] })
  const nameSave = useFormRequest(request, refreshMe)
  const landingSave = useFormRequest(request, refreshMe)
  const [landing, setLanding] = useState<string>(preferences?.landing_page ?? 'overview')
  const emailChange = useFormRequest(confirmed)
  const passwordChange = useFormRequest(confirmed, refreshMe)
  const accountDelete = useFormRequest(confirmed, () => onDeleted())

  const nameError = nameSave.error ? errorText(nameSave.error) : ''
  const emailError = emailChange.error ? errorText(emailChange.error) : ''
  const passwordError = passwordChange.error ? errorText(passwordChange.error) : ''

  return <PageContainer width="narrow" className="max-w-2xl">
    <PageHeader title={uiAccount.profile.title} />
    <Card><CardHeader><CardTitle>{uiAccount.profile.displayName}</CardTitle></CardHeader>
      <form onSubmit={(event) => { event.preventDefault(); nameSave.mutate({ method: 'PATCH', path: '/api/private/me', body: fields(event, ['name']) }) }}>
        <CardContent><FieldGroup><Field data-invalid={Boolean(nameError) || undefined}>
          <LabelTip htmlFor="display-name" tipLabel={pagesSettings.labelTip.about(uiAccount.profile.displayName)} tip={<>{uiAccount.profile.displayNameNote}</>}>{uiAccount.profile.displayName}</LabelTip>
          <Input id="display-name" name="name" defaultValue={name} autoComplete="name" required aria-invalid={Boolean(nameError) || undefined} aria-describedby={nameError ? 'display-name-error' : undefined} />
          {nameError ? <FieldError id="display-name-error">{nameError}</FieldError> : null}
          {nameSave.done ? <Status>{uiFlows.account.nameSaved}</Status> : null}
        </Field></FieldGroup></CardContent>
        <CardFooter><Button disabled={nameSave.isPending}>{nameSave.isPending ? uiFlows.common.saving : uiAccount.profile.saveName}</Button></CardFooter>
      </form></Card>
    <Card><CardHeader><CardTitle>{uiAccount.profile.landingTitle}</CardTitle></CardHeader>
      <CardContent><FieldGroup><Field data-invalid={Boolean(landingSave.error) || undefined}>
        <LabelTip htmlFor="landing-page" tipLabel={pagesSettings.labelTip.about(uiAccount.profile.landingTitle)} tip={<>{uiAccount.profile.landingNote} {uiAccount.profile.landingHint}</>}>{uiAccount.profile.afterSignIn}</LabelTip>
        <ActionSelect id="landing-page" label={uiAccount.profile.afterSignIn} value={landing} busy={landingSave.isPending}
          options={[{ value: 'overview', label: uiAccount.profile.sitesOverview }, { value: 'last_site', label: uiAccount.profile.lastSite }]}
          onChoose={(value) => { setLanding(value); landingSave.mutate({ method: 'PATCH', path: '/api/private/me', body: { preferences: { landing_page: value } } }, { onError: () => setLanding(landing) }) }} />
        {landingSave.error ? <FieldError>{errorText(landingSave.error)}</FieldError> : null}
        {landingSave.done ? <Status>{uiFlows.account.landingSaved}</Status> : null}
      </Field></FieldGroup></CardContent></Card>
    <Card><CardHeader><CardTitle>{en.language.title}</CardTitle></CardHeader>
      <CardContent><FieldGroup><Field><LabelTip htmlFor="interface-language" tipLabel={pagesSettings.labelTip.about(en.language.title)} tip={<>{en.language.description} {en.language.note}</>}>{en.language.label}{activeLocaleCode() !== 'en' && <span className="text-muted-foreground font-normal" lang="en"> · {languageWordInEnglish}</span>}</LabelTip>
        <ActionSelect id="interface-language" label={en.language.label} value={preferences?.locale || 'browser'} busy={localeSave.isPending}
          options={[{ value: 'browser', label: en.language.browserDefault }, ...pickerLocales.map((code) => ({ value: code, label: `${localeOptionLabel(code)}${manifest[code].reviewed ? '' : ` ${en.language.machineTranslated}`}` }))]}
          onChoose={(value) => localeSave.save(value === 'browser' ? '' : value as LocaleCode)} />
      </Field></FieldGroup></CardContent></Card>
    <Card><CardHeader><CardTitle>{uiAccount.profile.emailTitle}</CardTitle><CardDescription>{uiAccount.profile.emailNote(email)}</CardDescription></CardHeader>
      {proof !== 'none' ? <form onSubmit={(event) => { event.preventDefault(); emailChange.mutate({ method: 'POST', path: '/api/private/me/email', body: fields(event, ['new_email', 'password']) }) }}>
        <CardContent><FieldGroup>
          <Field><FieldLabel htmlFor="new-email">{uiAccount.profile.newEmail}</FieldLabel><Input id="new-email" name="new_email" type="email" autoComplete="email" spellCheck={false} autoCapitalize="none" required /></Field>
          {hasPassword ? <Field data-invalid={Boolean(emailError) || undefined}>
            <FieldLabel htmlFor="email-password">{uiAccount.profile.emailPassword}</FieldLabel>
            <PasswordInput id="email-password" name="password" autoComplete="current-password" required aria-invalid={Boolean(emailError) || undefined} aria-describedby={emailError ? 'email-change-error' : undefined} />
            {emailError ? <FieldError id="email-change-error">{emailError}</FieldError> : null}
          </Field> : emailError ? <FieldError>{emailError}</FieldError> : null}
          {emailChange.done ? <Status>{uiAccount.profile.emailSent}</Status> : null}
        </FieldGroup></CardContent>
        <CardFooter><Button disabled={emailChange.isPending}>{emailChange.isPending ? uiFlows.account.sending : uiAccount.profile.sendConfirmation}</Button></CardFooter>
      </form> : <CardContent><NoPasswordNotice /></CardContent>}</Card>
    <Card><CardHeader><CardTitle>{uiAccount.profile.passwordTitle}</CardTitle><CardDescription>{uiAccount.profile.passwordNote}</CardDescription></CardHeader>
      {proof !== 'none' ? <form onSubmit={(event) => { event.preventDefault(); const form = event.currentTarget; passwordChange.mutate({ method: 'POST', path: '/api/private/me/password', body: fields(event, ['current_password', 'new_password']) }, { onSuccess: () => form.reset() }) }}>
        <CardContent><FieldGroup>
          {hasPassword ? <Field data-invalid={Boolean(passwordError) || undefined}>
            <FieldLabel htmlFor="current-password">{uiAccount.profile.currentPassword}</FieldLabel>
            <PasswordInput id="current-password" name="current_password" autoComplete="current-password" required aria-invalid={Boolean(passwordError) || undefined} aria-describedby={passwordError ? 'password-change-error' : undefined} />
            {passwordError ? <FieldError id="password-change-error">{passwordError}</FieldError> : null}
          </Field> : passwordError ? <FieldError>{passwordError}</FieldError> : null}
          <Field>
            <FieldLabel htmlFor="new-password">{uiAccount.profile.newPassword}</FieldLabel>
            <PasswordInput id="new-password" name="new_password" autoComplete="new-password" minLength={6} required aria-describedby="new-password-hint" />
            <FieldDescription id="new-password-hint">{en.auth.passwordPolicy}</FieldDescription>
          </Field>
          {passwordChange.done ? <Status>{uiFlows.account.passwordChanged}</Status> : null}
          {passwordChange.done ? <StillConnectedNote /> : null}
        </FieldGroup></CardContent>
        <CardFooter><Button disabled={passwordChange.isPending}>{passwordChange.isPending ? uiFlows.account.changing : hasPassword ? uiAccount.profile.changePassword : en.auth.setPassword}</Button></CardFooter>
      </form> : <CardContent><NoPasswordNotice /></CardContent>}</Card>
    <Card><CardHeader><CardTitle>{uiAccount.profile.deleteTitle}</CardTitle><CardDescription>{uiAccount.profile.deleteNote}</CardDescription></CardHeader>
      {proof !== 'none' ? <form onSubmit={(event) => { event.preventDefault(); const data = new FormData(event.currentTarget); const body: Record<string, unknown> = { password: String(data.get('password') ?? '') }; if (totpEnabled && hasPassword) body.totp_code = secondFactorCode(event.currentTarget); accountDelete.reset(); setDeleteBody(body) }}>
        <CardContent><FieldGroup>
          {hasPassword ? <Field><FieldLabel htmlFor="delete-password">{uiAccount.profile.deletePassword}</FieldLabel><PasswordInput id="delete-password" name="password" autoComplete="current-password" required /></Field> : null}
          {hasPassword && totpEnabled ? <SecondFactorField /> : null}
        </FieldGroup></CardContent>
        <CardFooter><Button variant="destructive">{uiAccount.profile.deleteTitle}</Button></CardFooter>
      </form> : <CardContent><NoPasswordNotice /></CardContent>}</Card>
    <AlertDialog open={deleteBody !== null} onOpenChange={(open) => { if (!open && !accountDelete.isPending) setDeleteBody(null) }}>
      <AlertDialogContent>
        <AlertDialogHeader><AlertDialogTitle>{uiAccount.profile.deleteConfirmTitle}</AlertDialogTitle><AlertDialogDescription>{uiAccount.profile.deleteConfirmBody}</AlertDialogDescription></AlertDialogHeader>
        {accountDelete.error ? <FieldError>{errorText(accountDelete.error)}</FieldError> : null}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={accountDelete.isPending}>{uiAccount.profile.cancel}</AlertDialogCancel>
          <AlertDialogAction variant="destructive" disabled={accountDelete.isPending} onClick={(event) => { event.preventDefault(); if (deleteBody) accountDelete.mutate({ method: 'DELETE', path: '/api/private/me', body: deleteBody }) }}>{accountDelete.isPending ? uiFlows.account.deleting : uiAccount.profile.deleteForever}</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
    {reauthDialog}
  </PageContainer>
}
