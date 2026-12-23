import { Link } from '@tanstack/react-router'
import { useRef, useState, type FormEvent } from 'react'

import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent,
  AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { SecondFactorField, secondFactorCode } from '@/components/SecondFactorField'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { PasswordInput } from '@/features/auth/PasswordInput'
import { useCopyStatus } from '@/features/settings/InstallRecipes'
import { returnFocus } from '@/lib/returnFocus'
import { en } from '@/messages/en'
import { pagesAdmin } from '@/messages/pagesAdmin'
import { uiFlows } from '@/messages/uiFlows'
import { useAdminUser, useRevokeUserSessions, useSendPasswordReset, type AdminPasswordReset } from './adminApi'
import { AdminPage, ErrorLine, formatDate } from './AdminCommon'

export function AdminUserDetailPage({ userId, adminTotpEnabled = false }: { userId: number; adminTotpEnabled?: boolean }) {
  const user = useAdminUser(userId)
  const revoke = useRevokeUserSessions()
  const reset = useSendPasswordReset()
  const [confirm, setConfirm] = useState<'revoke' | 'reset' | null>(null)
  const [result, setResult] = useState<AdminPasswordReset | null>(null)
  const [notice, setNotice] = useState('')
  const { copied, copy } = useCopyStatus()
  // The dialogs have no trigger of their own to return the focus to. A new link comes first: it is shown only once.
  const revokeOpener = useRef<HTMLButtonElement>(null)
  const resetOpener = useRef<HTMLButtonElement>(null)
  const copyLink = useRef<HTMLButtonElement>(null)
  const newLink = useRef(false)
  const u = user.data
  const busy = revoke.isPending || reset.isPending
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
    <AdminPage title={u ? u.name || u.email : en.admin.users}>
      <Link to="/app/admin/users" className="text-sm underline">{en.admin.users}</Link>
      <ErrorLine error={user.error} />
      {user.isPending ? <p role="status" className="text-sm text-muted-foreground">{en.admin.loading}</p> : null}
      {u ? (
        <div className="flex flex-col gap-4">
          <div className="text-sm">
            <p className="break-all text-muted-foreground">{u.email}</p>
            <p>{pagesAdmin.userDetail.lastSignIn(formatDate(u.last_login_at))}</p>
            <p>{pagesAdmin.userDetail.activeSessions(u.active_sessions)}</p>
            <p>{u.two_factor_exempt ? pagesAdmin.userDetail.twoFactorExemptYes : pagesAdmin.userDetail.twoFactorExemptNo}</p>
          </div>
          <section aria-labelledby="user-memberships" className="flex flex-col gap-1">
            <h2 id="user-memberships" className="text-sm font-semibold">{pagesAdmin.userDetail.memberships(u.memberships.length)}</h2>
            {u.memberships.length === 0 ? <p className="text-sm text-muted-foreground">{en.admin.empty}</p> : null}
            <ul className="text-sm">{u.memberships.map((m) => <li key={m.org_id}>{m.org_name} <span className="text-muted-foreground">{m.role}</span></li>)}</ul>
          </section>
          <div className="flex flex-wrap gap-2">
            <Button ref={revokeOpener} type="button" variant="outline" className="max-sm:min-h-11" disabled={busy} onClick={() => { revoke.reset(); setNotice(''); setConfirm('revoke') }}>{pagesAdmin.userDetail.revokeSessions}</Button>
            <Button ref={resetOpener} type="button" variant="outline" className="max-sm:min-h-11" disabled={busy} onClick={() => { reset.reset(); setNotice(''); newLink.current = false; setConfirm('reset') }}>{pagesAdmin.userDetail.sendReset}</Button>
          </div>
          {notice ? <p role="status" className="text-sm text-muted-foreground">{notice}</p> : null}
          {result?.reset_url ? (
            <div className="flex flex-col gap-2">
              <p className="text-sm text-muted-foreground">{uiFlows.admin.linkHint}</p>
              <code className="rounded-md bg-muted px-3 py-2 text-xs break-all select-all" aria-label={uiFlows.admin.linkTitle}>{result.reset_url}</code>
              <div className="flex items-center gap-3">
                <Button ref={copyLink} type="button" variant="outline" onClick={() => void copy(result.reset_url ?? '')}>{uiFlows.common.copy}</Button>
                {copied ? <span role="status" className="text-sm text-muted-foreground">{copied === 'yes' ? uiFlows.common.copied : uiFlows.common.copyManual}</span> : null}
              </div>
            </div>
          ) : null}
        </div>
      ) : null}
      <AlertDialog open={confirm === 'revoke'} onOpenChange={(open) => { if (!open && !busy) setConfirm(null) }}>
        <AlertDialogContent onCloseAutoFocus={(event) => returnFocus(event, revokeOpener.current)}>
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
      <Dialog open={confirm === 'reset'} onOpenChange={(open) => { if (!open) closeReset() }}>
        <DialogContent onCloseAutoFocus={(event) => returnFocus(event, newLink.current ? copyLink.current : null, resetOpener.current)}>
          <DialogHeader>
            <DialogTitle>{pagesAdmin.userDetail.resetTitle}</DialogTitle>
            <DialogDescription>{pagesAdmin.userDetail.resetBody}</DialogDescription>
          </DialogHeader>
          <form className="flex flex-col gap-4" onSubmit={submitReset}>
            <FieldGroup>
              <Field data-invalid={Boolean(reset.error) || undefined}>
                <FieldLabel htmlFor="reset-password">{uiFlows.admin.yourPassword}</FieldLabel>
                <PasswordInput id="reset-password" name="password" autoComplete="current-password" required aria-invalid={Boolean(reset.error) || undefined} aria-describedby={reset.error ? 'reset-error' : undefined} />
              </Field>
              {adminTotpEnabled ? <SecondFactorField onSwitch={() => { if (reset.isError) reset.reset() }} /> : null}
              {reset.error ? <FieldError id="reset-error">{reset.error instanceof Error ? reset.error.message : String(reset.error)}</FieldError> : null}
            </FieldGroup>
            <DialogFooter>
              <Button type="button" variant="outline" disabled={reset.isPending} onClick={closeReset}>{uiFlows.common.cancel}</Button>
              <Button type="submit" disabled={reset.isPending}>{reset.isPending ? uiFlows.common.saving : uiFlows.admin.confirm}</Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    </AdminPage>
  )
}
