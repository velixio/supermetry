import { Link } from '@tanstack/react-router'
import { useState, type FormEvent } from 'react'

import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent,
  AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Badge } from '@/components/ui/badge'
import { NoPasswordNotice, useProof } from '@/components/NoPasswordNotice'
import { SecondFactorField, secondFactorCode } from '@/components/SecondFactorField'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { PasswordInput } from '@/features/auth/PasswordInput'
import { useInstanceConfig } from '@/lib/instanceConfig'
import { loadPage } from '@/lib/returnFocus'
import { resetAfterLogin } from '@/lib/session-lifecycle'
import { useLoadMore } from '@/lib/useLoadMore'
import { useReauth } from '@/lib/useReauth'
import { mainAdmin } from '@/messages/mainAdmin'
import { pagesAdmin } from '@/messages/pagesAdmin'
import { sso } from '@/messages/sso'
import { uiFlows } from '@/messages/uiFlows'
import {
  useAdminUsers, type AdminSort, useCreateAdminUser, useImpersonateUser, usePasswordLinkState, useUpdateAdminUser,
  type AdminUser, type AdminUserCreated, type AdminUserPatch,
} from './adminApi'
import { AdminPage, ErrorLine, LoadMore, SearchForm, SortHeader, useAdminSort, cellClass, formatDate, rowFocusClass, tableClass, useAdminSearch } from './AdminCommon'
import { OneTimeLink } from './OneTimeLink'

const errorText = (error: unknown) => (error instanceof Error ? error.message : String(error))

function CreateUserDialog({ open, onOpenChange, onCreated }: { open: boolean; onOpenChange: (open: boolean) => void; onCreated: (email: string) => void }) {
  const create = useCreateAdminUser()
  const [sendReset, setSendReset] = useState(true)
  const [created, setCreated] = useState<AdminUserCreated | null>(null)
  const linkState = usePasswordLinkState(created?.id ?? 0, created?.reset_id)
  const linkOpen = created !== null && linkState === 'open'
  const close = (next: boolean) => {
    if (create.isPending) return
    if (!next) {
      create.reset()
      setCreated(null)
      setSendReset(true)
    }
    onOpenChange(next)
  }
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    const value = (name: string) => String(data.get(name) ?? '').trim()
    create.mutate(
      { email: value('email'), ...(value('name') ? { name: value('name') } : {}), ...(value('org_name') ? { org_name: value('org_name') } : {}), send_reset: sendReset },
      {
        onSuccess: (user) => {
          onCreated(user.email)
          if (user.reset_url) setCreated(user)
          else close(false)
        },
      },
    )
  }
  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent
        step={created ? 'link' : 'form'}
        {...(created ? { 'aria-describedby': linkOpen ? 'one-time-link-hint' : undefined } : {})}
        // The link is shown only once, so a stray key or click must not close it.
        onEscapeKeyDown={(event) => { if (linkOpen) event.preventDefault() }}
        onInteractOutside={(event) => { if (linkOpen) event.preventDefault() }}
      >
        <DialogHeader>
          <DialogTitle>{created ? uiFlows.admin.linkTitle : uiFlows.admin.addUserTitle}</DialogTitle>
          {created ? null : <DialogDescription>{uiFlows.admin.addUserDescription}</DialogDescription>}
        </DialogHeader>
        {created?.reset_url ? (
          <div className="flex flex-col gap-3">
            <OneTimeLink userId={created.id} url={created.reset_url} resetId={created.reset_id} hintId="one-time-link-hint" />
            <DialogFooter><Button type="button" onClick={() => close(false)}>{uiFlows.common.close}</Button></DialogFooter>
          </div>
        ) : (
          <form className="flex flex-col gap-4" onSubmit={submit}>
            <FieldGroup>
              <Field data-invalid={Boolean(create.error) || undefined}>
                <FieldLabel htmlFor="admin-new-email">{uiFlows.admin.email}</FieldLabel>
                <Input id="admin-new-email" name="email" type="email" required autoComplete="off" spellCheck={false} autoCapitalize="none" aria-invalid={Boolean(create.error) || undefined} aria-describedby={create.error ? 'admin-new-error' : undefined} />
              </Field>
              <Field>
                <FieldLabel htmlFor="admin-new-name">{uiFlows.admin.name}</FieldLabel>
                <Input id="admin-new-name" name="name" autoComplete="off" maxLength={200} aria-describedby="admin-new-name-hint" />
                <FieldDescription id="admin-new-name-hint">{uiFlows.admin.nameHint}</FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor="admin-new-org">{uiFlows.admin.orgName}</FieldLabel>
                <Input id="admin-new-org" name="org_name" autoComplete="off" maxLength={100} aria-describedby="admin-new-org-hint" />
                <FieldDescription id="admin-new-org-hint">{uiFlows.admin.orgNameHint}</FieldDescription>
              </Field>
              <Field orientation="horizontal">
                <Checkbox id="admin-new-reset" checked={sendReset} onCheckedChange={(checked) => setSendReset(checked === true)} aria-describedby="admin-new-reset-hint" />
                <div className="flex flex-col gap-1">
                  <FieldLabel htmlFor="admin-new-reset" className="font-normal">{uiFlows.admin.sendReset}</FieldLabel>
                  <FieldDescription id="admin-new-reset-hint">{uiFlows.admin.sendResetHint}</FieldDescription>
                </div>
              </Field>
              {create.error ? <FieldError id="admin-new-error">{errorText(create.error)}</FieldError> : null}
            </FieldGroup>
            <DialogFooter>
              <Button type="button" variant="outline" disabled={create.isPending} onClick={() => close(false)}>{uiFlows.common.cancel}</Button>
              <Button type="submit" disabled={create.isPending}>{create.isPending ? uiFlows.admin.creating : uiFlows.admin.create}</Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}

function ImpersonateDialog({ user, adminTotpEnabled, onClose, onSignedIn }: { user: AdminUser | null; adminTotpEnabled: boolean; onClose: () => void; onSignedIn: () => void }) {
  const { withReauth, reauthDialog } = useReauth()
  const impersonate = useImpersonateUser(withReauth)
  const proof = useProof()
  const hasPassword = proof === 'password'
  const close = () => {
    if (impersonate.isPending) return
    impersonate.reset()
    onClose()
  }
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!user) return
    const data = new FormData(event.currentTarget)
    // Not the onSuccess of mutate: it is not called if the page has changed before the answer.
    void impersonate.mutateAsync(
      { id: user.id, password: String(data.get('password') ?? ''), totpCode: secondFactorCode(event.currentTarget) || undefined },
    ).then(onSignedIn, () => undefined)
  }
  return (<>
    <Dialog open={user !== null} onOpenChange={(open) => { if (!open) close() }}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{user ? uiFlows.admin.signInAsTitle(user.email) : uiFlows.admin.signInAs}</DialogTitle>
          <DialogDescription>{uiFlows.admin.signInAsBody}</DialogDescription>
        </DialogHeader>
        <form className="flex flex-col gap-4" onSubmit={submit}>
          <FieldGroup>
            {hasPassword ? <Field data-invalid={Boolean(impersonate.error) || undefined}>
              <FieldLabel htmlFor="impersonate-password">{uiFlows.admin.yourPassword}</FieldLabel>
              <PasswordInput id="impersonate-password" name="password" autoComplete="current-password" required aria-invalid={Boolean(impersonate.error) || undefined} aria-describedby={impersonate.error ? 'impersonate-error' : undefined} />
            </Field> : proof === 'none' ? <NoPasswordNotice /> : null}
            {hasPassword && adminTotpEnabled ? <SecondFactorField onSwitch={() => { if (impersonate.isError) impersonate.reset() }} /> : null}
            {impersonate.error ? <FieldError id="impersonate-error">{errorText(impersonate.error)}</FieldError> : null}
          </FieldGroup>
          <DialogFooter>
            <Button type="button" variant="outline" disabled={impersonate.isPending} onClick={close}>{uiFlows.common.cancel}</Button>
            {proof !== 'none' ? <Button type="submit" disabled={impersonate.isPending}>{impersonate.isPending ? uiFlows.admin.signingIn : uiFlows.admin.signInAs}</Button> : null}
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
    {reauthDialog}
  </>)
}

type PendingAction = { user: AdminUser; patch: AdminUserPatch; title: string; body: string } | null

/** The browser now belongs to the user: all tabs give up the pages of the administrator. */
function openAsUser() {
  resetAfterLogin()
  loadPage('/app')
}

export function AdminUsersPage({ currentUserId, adminTotpEnabled = false, search: urlSearch, onSearch, sort: urlSort, onSort, onImpersonated = openAsUser }: {
  currentUserId?: number
  /** Whether the signed-in admin uses two-factor authentication (their code is then required to sign in as a user). */
  adminTotpEnabled?: boolean
  search?: string
  onSearch?: (value: string) => void
  sort?: AdminSort
  onSort?: (sort: AdminSort) => void
  onImpersonated?: () => void
}) {
  const [search, setSearch] = useAdminSearch(urlSearch, onSearch)
  const [chosen, setSort] = useAdminSort(urlSort, onSort)
  const sort: AdminSort = chosen.sort ? chosen : { sort: 'last_login_at', order: 'desc' }
  const users = useAdminUsers(search, sort)
  const config = useInstanceConfig().data
  // The server refuses new accounts then: nobody could sign in to them.
  const inviteOnly = config?.password_signin ? config.sso : undefined
  const { list, loadMore, loadMoreError, listError } = useLoadMore<HTMLTableSectionElement>(users, users.data?.data.length ?? 0, JSON.stringify([search, sort]))
  const update = useUpdateAdminUser()
  const [pending, setPending] = useState<PendingAction>(null)
  const [creating, setCreating] = useState(false)
  const [impersonating, setImpersonating] = useState<AdminUser | null>(null)
  const [notice, setNotice] = useState('')

  const act = (user: AdminUser, patch: AdminUserPatch) => {
    setNotice('')
    update.mutate({ id: user.id, patch }, { onSuccess: () => setNotice(uiFlows.admin.actionDone) })
  }

  return (
    <AdminPage title={mainAdmin.users}>
      <div className="flex flex-wrap items-end justify-between gap-3">
        <SearchForm onSearch={setSearch} initial={search} />
        {inviteOnly ? null : <Button type="button" className="max-sm:min-h-11" onClick={() => setCreating(true)}>{uiFlows.admin.addUser}</Button>}
      </div>
      {inviteOnly ? <p className="text-sm text-muted-foreground">{sso.admin.inviteOnly(inviteOnly.name)}</p> : null}
      <ErrorLine error={listError ?? (pending ? null : update.error)} />
      {notice ? <p role="status" className="text-sm text-muted-foreground">{notice}</p> : null}
      {users.isPending ? <p role="status" className="text-sm text-muted-foreground">{mainAdmin.loading}</p> : null}
      {users.data && users.data.data.length === 0 ? <p className="text-sm text-muted-foreground">{mainAdmin.empty}</p> : null}
      {users.data && users.data.data.length > 0 ? (
        <div className="relative overflow-x-auto rounded-lg" tabIndex={0}>
          <table className={tableClass}>
            <caption className="sr-only">{mainAdmin.users}</caption>
            <thead className="bg-muted/40 text-xs uppercase text-muted-foreground">
              <tr><SortHeader field="email" label={pagesAdmin.users.columns.user} sort={sort} onSort={setSort} /><th scope="col" className={cellClass}>{pagesAdmin.users.columns.status}</th><SortHeader field="created_at" label={pagesAdmin.users.columns.created} sort={sort} onSort={setSort} /><SortHeader field="last_login_at" label={pagesAdmin.users.columns.lastSignIn} sort={sort} onSort={setSort} /><th scope="col" className={cellClass}>{pagesAdmin.users.columns.actions}</th></tr>
            </thead>
            <tbody ref={list}>
              {users.data.data.map((user) => {
                const self = user.id === currentUserId
                return (
                  <tr key={user.id} data-testid="admin-user-row" tabIndex={-1} className={rowFocusClass}>
                    <td className={cellClass}><div className="font-medium">{user.name}</div><div className="break-all text-muted-foreground">{user.email}</div></td>
                    <td className={cellClass}>
                      <div className="flex flex-wrap gap-1">
                        {user.instance_admin ? <Badge variant="secondary">{mainAdmin.instanceAdmin}</Badge> : null}
                        {user.disabled ? <Badge variant="destructive">{mainAdmin.disabled}</Badge> : null}
                        {user.password_reset_required ? <Badge variant="outline">{mainAdmin.resetRequired}</Badge> : null}
                        {user.totp_enabled ? <Badge variant="outline">{mainAdmin.twoFactorOn}</Badge> : null}
                        <Link to="/app/admin/users/$userId" params={{ userId: String(user.id) }} className="text-xs underline">{mainAdmin.details}</Link>
                      </div>
                    </td>
                    <td className={cellClass}>{formatDate(user.created_at, '')}</td>
                    <td className={cellClass}>{formatDate(user.last_login_at)}</td>
                    <td className={cellClass}>
                      <div className="flex flex-wrap gap-1">
                        <Button size="sm" variant="outline" className="max-sm:min-h-11" disabled={update.isPending || self}
                          aria-label={user.disabled ? pagesAdmin.users.enableFor(user.email) : pagesAdmin.users.disableFor(user.email)}
                          onClick={() => user.disabled
                            ? act(user, { disabled: false })
                            : setPending({ user, patch: { disabled: true }, title: uiFlows.admin.disableTitle(user.email), body: mainAdmin.confirmDisable })}>
                          {user.disabled ? mainAdmin.enable : mainAdmin.disable}
                        </Button>
                        <Button size="sm" variant="outline" className="max-sm:min-h-11" disabled={update.isPending || user.password_reset_required}
                          aria-label={pagesAdmin.users.requireResetFor(user.email)} onClick={() => act(user, { password_reset_required: true })}>
                          {mainAdmin.requireReset}
                        </Button>
                        <Button size="sm" variant="outline" className="max-sm:min-h-11" disabled={update.isPending || (self && user.instance_admin)}
                          aria-label={user.instance_admin ? pagesAdmin.users.demoteFor(user.email) : pagesAdmin.users.promoteFor(user.email)}
                          onClick={() => user.instance_admin
                            ? setPending({ user, patch: { instance_admin: false }, title: uiFlows.admin.demoteTitle(user.email), body: mainAdmin.confirmDemote })
                            : act(user, { instance_admin: true })}>
                          {user.instance_admin ? mainAdmin.demote : mainAdmin.promote}
                        </Button>
                        <Button size="sm" variant="outline" className="max-sm:min-h-11"
                          disabled={self || user.instance_admin || user.disabled || user.password_reset_required}
                          aria-label={uiFlows.admin.signInAsAria(user.email)} onClick={() => setImpersonating(user)}>
                          {uiFlows.admin.signInAs}
                        </Button>
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      ) : null}
      <LoadMore query={users} loadMore={loadMore} error={loadMoreError} />
      <AlertDialog open={pending !== null} onOpenChange={(open) => { if (!open && !update.isPending) { update.reset(); setPending(null) } }}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{pending?.title}</AlertDialogTitle>
            <AlertDialogDescription>{pending?.body}</AlertDialogDescription>
          </AlertDialogHeader>
          {pending ? <ErrorLine error={update.error} /> : null}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={update.isPending}>{uiFlows.common.cancel}</AlertDialogCancel>
            <AlertDialogAction variant="destructive" disabled={update.isPending} onClick={(event) => {
              event.preventDefault()
              if (!pending) return
              update.mutate({ id: pending.user.id, patch: pending.patch }, { onSuccess: () => { setPending(null); setNotice(uiFlows.admin.actionDone) } })
            }}>
              {update.isPending ? uiFlows.common.saving : uiFlows.admin.confirm}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      <CreateUserDialog open={creating} onOpenChange={setCreating} onCreated={(email) => setNotice(uiFlows.admin.created(email))} />
      <ImpersonateDialog user={impersonating} adminTotpEnabled={adminTotpEnabled} onClose={() => setImpersonating(null)} onSignedIn={onImpersonated} />
    </AdminPage>
  )
}
