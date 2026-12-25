import { Link } from '@tanstack/react-router'
import { useRef, useState, type FormEvent } from 'react'

import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent,
  AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { NoPasswordNotice, useProof } from '@/components/NoPasswordNotice'
import { SecondFactorField, secondFactorCode } from '@/components/SecondFactorField'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { PasswordInput } from '@/features/auth/PasswordInput'
import { ApiProblem } from '@/lib/apiProblem'
import { useInstanceConfig } from '@/lib/instanceConfig'
import { isReauthRequired } from '@/lib/reauth'
import { focusInstead } from '@/lib/returnFocus'
import { useReauth } from '@/lib/useReauth'
import { mainAdmin } from '@/messages/mainAdmin'
import { pagesAdmin } from '@/messages/pagesAdmin'
import { sso } from '@/messages/sso'
import { uiFlows } from '@/messages/uiFlows'
import { useAdminUser, useDisconnectUser, useRevokeUserSessions, useSendPasswordReset, type AdminPasswordReset } from './adminApi'
import { AdminPage, ErrorLine, formatDate } from './AdminCommon'
import { OneTimeLink } from './OneTimeLink'

/** Long texts and names wrap on a narrow phone. */
const wrap = 'h-auto min-h-9 max-w-full whitespace-normal max-sm:min-h-11'

export function AdminUserDetailPage({ userId, adminTotpEnabled = false }: { userId: number; adminTotpEnabled?: boolean }) {
  const user = useAdminUser(userId)
  const revoke = useRevokeUserSessions()
  const { withReauth, reauthDialog } = useReauth(undefined, { requireTotp: adminTotpEnabled })
  const reset = useSendPasswordReset(withReauth)
  const disconnect = useDisconnectUser(withReauth)
  const config = useInstanceConfig().data
  const proof = useProof()
  const hasPassword = proof === 'password'
  const [confirm, setConfirm] = useState<'revoke' | 'reset' | 'disconnect' | null>(null)
  const [result, setResult] = useState<AdminPasswordReset | null>(null)
  const [notice, setNotice] = useState('')
  // A new link gets the focus when the dialog closes: it is shown only once.
  const copyLink = useRef<HTMLButtonElement>(null)
  const newLink = useRef(false)
  const u = user.data
  const busy = revoke.isPending || reset.isPending || disconnect.isPending
  const provider = config?.sso?.name
  const linked = u?.sso_linked
  // This person could not sign in any more: a password comes first.
  const needsPassword = disconnect.error instanceof ApiProblem && disconnect.error.code === 'sso_last_sign_in'
  const disconnectError = !disconnect.error || needsPassword || isReauthRequired(disconnect.error) ? undefined
    : provider && disconnect.error instanceof ApiProblem && disconnect.error.code === 'password_signin_off' ? sso.account.onlyWay(provider)
      : provider && disconnect.error instanceof ApiProblem && disconnect.error.code === 'sso_not_connected' ? sso.admin.notConnected(provider)
        : disconnect.error
  const resetButton = useRef<HTMLButtonElement>(null)
  const noticeLine = useRef<HTMLParagraphElement>(null)
  // Also from the hint that disappears then, so the focus always returns to the button that stays.
  const openReset = () => { reset.reset(); disconnect.reset(); setNotice(''); newLink.current = false; setConfirm('reset') }
  const run = () => {
    revoke.mutate(userId, { onSuccess: () => { setConfirm(null); setNotice(pagesAdmin.userDetail.sessionsRevoked) } })
  }
  const closeReset = () => {
    if (reset.isPending) return
    reset.reset()
    setConfirm(null)
  }
  const submitReset = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    reset.mutate(
      { id: userId, password: String(data.get('password') ?? ''), totpCode: secondFactorCode(event.currentTarget) || undefined },
      { onSuccess: (r) => { newLink.current = Boolean(r.reset_url); setConfirm(null); setResult(r); setNotice(r.sent ? pagesAdmin.userDetail.resetEmailSent : '') } },
    )
  }
  return (
    <AdminPage title={u ? u.name || u.email : mainAdmin.users}>
      <Link to="/app/admin/users" className="text-sm underline">{mainAdmin.users}</Link>
      <ErrorLine error={user.error} />
      {user.isPending ? <p role="status" className="text-sm text-muted-foreground">{mainAdmin.loading}</p> : null}
      {u ? (
        <div className="flex flex-col gap-4">
          <div className="text-sm">
            <p className="break-all text-muted-foreground">{u.email}</p>
            <p>{pagesAdmin.userDetail.lastSignIn(formatDate(u.last_login_at))}</p>
            <p>{pagesAdmin.userDetail.activeSessions(u.active_sessions)}</p>
            <p>{u.two_factor_exempt ? pagesAdmin.userDetail.twoFactorExemptYes : pagesAdmin.userDetail.twoFactorExemptNo}</p>
            {provider && linked !== undefined ? <p>{linked ? sso.admin.connected(provider) : sso.admin.notConnected(provider)}</p> : null}
            {provider && linked ? config?.password_signin ? <p className="text-muted-foreground">{sso.account.onlyWay(provider)}</p>
              : u.instance_admin ? <p className="text-muted-foreground">{sso.admin.ownOnly}</p> : null : null}
          </div>
          <section aria-labelledby="user-memberships" className="flex flex-col gap-1">
            <h2 id="user-memberships" className="text-sm font-semibold">{pagesAdmin.userDetail.memberships(u.memberships.length)}</h2>
            {u.memberships.length === 0 ? <p className="text-sm text-muted-foreground">{mainAdmin.empty}</p> : null}
            <ul className="text-sm">{u.memberships.map((m) => <li key={m.org_id}>{m.org_name} <span className="text-muted-foreground">{m.role}</span></li>)}</ul>
          </section>
          <div className="flex flex-wrap gap-2">
            <Button type="button" variant="outline" className={wrap} disabled={busy} onClick={() => { revoke.reset(); setNotice(''); setConfirm('revoke') }}>{pagesAdmin.userDetail.revokeSessions}</Button>
            <Button ref={resetButton} type="button" variant="outline" className={wrap} disabled={busy} onClick={openReset}>{pagesAdmin.userDetail.sendReset}</Button>
            {provider && linked && !u.instance_admin && !config?.password_signin ? (
              <Button type="button" variant="outline" className={wrap} disabled={busy} onClick={() => { disconnect.reset(); setNotice(''); setConfirm('disconnect') }}>{sso.account.disconnect(provider)}</Button>
            ) : null}
          </div>
          {needsPassword ? (
            <div role="alert" className="flex flex-col items-start gap-2 rounded-lg bg-muted/40 p-3 text-sm">
              <p>{sso.admin.noPassword}</p>
              <Button type="button" variant="outline" className={wrap} disabled={busy} onClick={openReset}>{pagesAdmin.userDetail.sendReset}</Button>
            </div>
          ) : null}
          {notice ? <p ref={noticeLine} tabIndex={-1} role="status" className="text-sm text-muted-foreground outline-none">{notice}</p> : null}
          {result?.reset_url ? (
            <OneTimeLink key={result.reset_url} userId={userId} url={result.reset_url} resetId={result.reset_id} copyRef={copyLink} />
          ) : null}
        </div>
      ) : null}
      <AlertDialog open={confirm === 'revoke'} onOpenChange={(open) => { if (!open && !busy) setConfirm(null) }}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{pagesAdmin.userDetail.revokeTitle}</AlertDialogTitle>
            <AlertDialogDescription>{pagesAdmin.userDetail.revokeBody}</AlertDialogDescription>
          </AlertDialogHeader>
          <ErrorLine error={revoke.error} />
          <AlertDialogFooter>
            <AlertDialogCancel disabled={busy}>{uiFlows.common.cancel}</AlertDialogCancel>
            <AlertDialogAction variant="destructive" disabled={busy} onClick={(event) => { event.preventDefault(); run() }}>{busy ? uiFlows.common.saving : uiFlows.admin.confirm}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      <AlertDialog open={confirm === 'disconnect'} onOpenChange={(open) => { if (!open && !busy) setConfirm(null) }}>
        {/* Disconnecting removes its button; the notice then says what happened. */}
        <AlertDialogContent onCloseAutoFocus={(event) => focusInstead(event, noticeLine.current)}>
          <AlertDialogHeader>
            <AlertDialogTitle>{provider ? sso.account.disconnect(provider) : null}</AlertDialogTitle>
            <AlertDialogDescription>{provider ? sso.admin.disconnectBody(provider) : null}</AlertDialogDescription>
          </AlertDialogHeader>
          <ErrorLine error={disconnectError} />
          <AlertDialogFooter>
            <AlertDialogCancel disabled={busy}>{uiFlows.common.cancel}</AlertDialogCancel>
            <AlertDialogAction variant="destructive" disabled={busy} onClick={(event) => {
              event.preventDefault()
              disconnect.mutate(userId, {
                onSuccess: () => { setConfirm(null); setNotice(provider ? sso.account.disconnected(provider) : '') },
                onError: (error) => { if (error instanceof ApiProblem && error.code === 'sso_last_sign_in') setConfirm(null) },
              })
            }}>{busy ? uiFlows.common.saving : uiFlows.admin.confirm}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      {reauthDialog}
      <Dialog open={confirm === 'reset'} onOpenChange={(open) => { if (!open) closeReset() }}>
        <DialogContent onCloseAutoFocus={(event) => focusInstead(event, newLink.current ? copyLink.current : resetButton.current)}>
          <DialogHeader>
            <DialogTitle>{pagesAdmin.userDetail.resetTitle}</DialogTitle>
            <DialogDescription>{pagesAdmin.userDetail.resetBody}</DialogDescription>
          </DialogHeader>
          <form className="flex flex-col gap-4" onSubmit={submitReset}>
            <FieldGroup>
              {hasPassword ? <Field data-invalid={Boolean(reset.error) || undefined}>
                <FieldLabel htmlFor="reset-password">{uiFlows.admin.yourPassword}</FieldLabel>
                <PasswordInput id="reset-password" name="password" autoComplete="current-password" required aria-invalid={Boolean(reset.error) || undefined} aria-describedby={reset.error ? 'reset-error' : undefined} />
              </Field> : proof === 'none' ? <NoPasswordNotice /> : null}
              {hasPassword && adminTotpEnabled ? <SecondFactorField onSwitch={() => { if (reset.isError) reset.reset() }} /> : null}
              {reset.error ? <FieldError id="reset-error">{reset.error instanceof Error ? reset.error.message : String(reset.error)}</FieldError> : null}
            </FieldGroup>
            <DialogFooter>
              <Button type="button" variant="outline" disabled={reset.isPending} onClick={closeReset}>{uiFlows.common.cancel}</Button>
              {proof !== 'none' ? <Button type="submit" disabled={reset.isPending}>{reset.isPending ? uiFlows.common.saving : uiFlows.admin.confirm}</Button> : null}
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    </AdminPage>
  )
}
