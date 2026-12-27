import { pagesSettingsMembers } from '@/messages/pagesSettingsMembers'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { ConfirmDangerDialog } from '@/components/ConfirmDangerDialog'
import { useReauth } from '@/lib/useReauth'
import { Field, FieldError, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { ApiProblem } from '@/lib/apiProblem'
import { activeLocale } from '@/lib/i18n/intl'
import { uiFlows } from '@/messages/uiFlows'

import { type MemberRole } from './MemberRoleSelect'
import { grantLabel, MemberAccessControls, siteAccessLabel, type MemberAccess } from './MemberAccessControls'
import { useCopyStatus } from './InstallRecipes'
import { privateRequest, type ListResponse } from './privateApi'

type Member = {
  user_id: number
  email: string
  name: string
  role: MemberRole
  site_ids: number[] | null
  capabilities: string[]
  billing_admin: boolean
}

type Invitation = {
  id: number
  email: string
  role: MemberRole
  expires_at: string
  accepted_at?: string
  revoked_at?: string
  site_ids: number[] | null
  capabilities: string[]
  billing_admin: boolean
}

/** Older servers may omit the id or the email outcome. */
type CreatedInvitation = { id?: number; link: string; email?: 'sent' | 'not_configured' | 'failed' }

function createdNotice(created: CreatedInvitation, email: string): string {
  const t = uiFlows.invitations
  switch (created.email) {
    case 'sent': return t.emailSent(email)
    case 'not_configured': return t.emailNotConfigured(email)
    case 'failed': return t.emailFailed(email)
    default: return t.sent(email)
  }
}

const roleRank: Record<MemberRole, number> = { viewer: 0, editor: 1, admin: 2, owner: 3 }

/** The fields of `next` that differ from `current`, so a save never rewrites untouched grants. */
export function accessChanges(current: MemberAccess, next: MemberAccess): Partial<MemberAccess> {
  const changes: Partial<MemberAccess> = {}
  if (next.role !== current.role) changes.role = next.role
  const sameSites = current.site_ids === null || next.site_ids === null
    ? current.site_ids === next.site_ids
    : current.site_ids.length === next.site_ids.length && current.site_ids.every((id) => next.site_ids!.includes(id))
  if (!sameSites) changes.site_ids = next.site_ids
  const sameCapabilities = current.capabilities.length === next.capabilities.length && current.capabilities.every((item) => next.capabilities.includes(item))
  if (!sameCapabilities) changes.capabilities = next.capabilities
  return changes
}

/** True when a change takes away something the member has now: a lower role, fewer sites or grants. */
export function reducesAccess(current: MemberAccess, next: MemberAccess): boolean {
  if (roleRank[next.role] < roleRank[current.role]) return true
  if (next.site_ids !== null && (current.site_ids === null || current.site_ids.some((id) => !next.site_ids!.includes(id)))) return true
  return current.capabilities.some((item) => !next.capabilities.includes(item))
}

function Page({ title, description, children }: { title: string; description: string; children: ReactNode }) {
  return (
    <PageContainer width="narrow">
      <PageHeader title={title} description={description} />
      {children}
    </PageContainer>
  )
}

function Surface({ children, label }: { children: ReactNode; label?: string }) {
  return <section aria-label={label} className="flex flex-col gap-4 rounded-lg bg-card p-4 md:p-5 text-card-foreground">{children}</section>
}

function ErrorLine({ error }: { error: unknown }) {
  if (!error) return null
  return <p role="alert" className="text-sm text-destructive">{error instanceof Error ? error.message : String(error)}</p>
}

function Notice({ children }: { children: ReactNode }) {
  return <p role="status" className="text-sm text-muted-foreground">{children}</p>
}

function ConfirmDialog({ open, title, body, confirm, destructive = true, pending = false, error, onConfirm, onCancel }: {
  open: boolean; title: string; body: string; confirm: string; destructive?: boolean; pending?: boolean; error?: unknown
  onConfirm: () => void; onCancel: () => void
}) {
  return (
    <AlertDialog open={open} onOpenChange={(next) => { if (!next && !pending) onCancel() }}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          <AlertDialogDescription>{body}</AlertDialogDescription>
        </AlertDialogHeader>
        <ErrorLine error={error} />
        <AlertDialogFooter>
          <AlertDialogCancel disabled={pending}>{uiFlows.common.cancel}</AlertDialogCancel>
          <AlertDialogAction variant={destructive ? 'destructive' : 'default'} disabled={pending} onClick={(event) => { event.preventDefault(); onConfirm() }}>
            {pending ? uiFlows.common.saving : confirm}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

function accessOf(member: Member): MemberAccess {
  return { role: member.role, site_ids: member.site_ids ?? null, capabilities: member.capabilities ?? [] }
}

function MemberRow({ member, isSelf, actorRole, sites, orgId, onSaved, onRemoved }: {
  member: Member; isSelf: boolean; actorRole: MemberRole; sites: { id: number; name: string }[]; orgId: number
  onSaved: (name: string) => void; onRemoved: (name: string) => void
}) {
  const queryClient = useQueryClient()
  const { withReauth, reauthDialog } = useReauth()
  const original = accessOf(member)
  const [draft, setDraft] = useState<MemberAccess>(original)
  const [confirming, setConfirming] = useState<'reduce' | null>(null)
  const changes = accessChanges(original, draft)
  const dirty = Object.keys(changes).length > 0
  const display = member.name || member.email
  const locked = member.role === 'owner' && actorRole !== 'owner'
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ['members', orgId] })
    void queryClient.invalidateQueries({ queryKey: ['me'] })
  }
  const update = useMutation({
    mutationFn: (body: Partial<MemberAccess>) => privateRequest<void>('PATCH', `/api/private/orgs/${orgId}/members/${member.user_id}`, { orgId, body }),
    onSuccess: () => {
      setConfirming(null)
      onSaved(display)
      refresh()
    },
  })
  const remove = useMutation({
    mutationFn: () => privateRequest<void>('DELETE', `/api/private/orgs/${orgId}/members/${member.user_id}`, { orgId }),
    onSuccess: () => {
      onRemoved(display)
      refresh()
    },
  })
  const save = () => {
    if (reducesAccess(original, draft)) setConfirming('reduce')
    else void saveChanges()
  }
  // Role changes are step-up protected: on "reauth_required" the password dialog opens and the call is retried once.
  const saveChanges = () => withReauth(() => update.mutateAsync(changes)).catch(() => undefined)
  return (
    <li className="flex flex-col gap-4">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <p className="text-sm font-medium">{member.name}{isSelf ? <span className="ms-1 font-normal text-muted-foreground">{uiFlows.members.you}</span> : null}</p>
          <p className="break-all text-xs text-muted-foreground">{member.email}</p>
        </div>
        {!isSelf && !locked ? (
          <ConfirmDangerDialog
            trigger={
              <Button type="button" size="sm" variant="outline" aria-label={uiFlows.members.removeAria(display)} disabled={remove.isPending} onClick={() => remove.reset()}>
                {uiFlows.members.remove}
              </Button>
            }
            title={uiFlows.members.removeTitle(display)}
            description={uiFlows.members.removeBody}
            confirmLabel={uiFlows.members.removeConfirm}
            onConfirm={() => withReauth(() => remove.mutateAsync())}
          />
        ) : null}
      </div>
      <MemberAccessControls
        value={draft}
        actorRole={actorRole}
        sites={sites}
        disabled={locked || update.isPending}
        onChange={(next) => setDraft((current) => ({ ...current, ...next }))}
      />
      {update.error && confirming === null ? <ErrorLine error={update.error} /> : null}
      {dirty ? (
        <div className="flex flex-wrap gap-2">
          <Button type="button" size="sm" disabled={update.isPending} onClick={save}>{update.isPending ? uiFlows.common.saving : uiFlows.common.saveChanges}</Button>
          <Button type="button" size="sm" variant="ghost" disabled={update.isPending} onClick={() => { update.reset(); setDraft(original) }}>{uiFlows.members.discard}</Button>
        </div>
      ) : null}
      <ConfirmDialog
        open={confirming === 'reduce'}
        title={uiFlows.members.reduceTitle(display)}
        body={uiFlows.members.reduceBody}
        confirm={uiFlows.members.reduceConfirm}
        pending={update.isPending}
        error={update.error}
        onConfirm={() => void saveChanges()}
        onCancel={() => { update.reset(); setConfirming(null) }}
      />
      {remove.error ? <ErrorLine error={remove.error} /> : null}
      {reauthDialog}
    </li>
  )
}

/** Lets any member remove themselves; the last owner is told what to do instead. */
export function LeaveOrganization({ orgId, orgName, onLeft = () => window.location.assign('/app') }: { orgId: number; orgName: string; onLeft?: () => void }) {
  const [open, setOpen] = useState(false)
  const leave = useMutation({
    mutationFn: () => privateRequest<void>('DELETE', `/api/private/orgs/${orgId}/membership`, { orgId }),
    onSuccess: () => {
      setOpen(false)
      onLeft()
    },
  })
  const lastOwner = leave.error && typeof leave.error === 'object' && 'status' in leave.error && (leave.error as { status?: number }).status === 409
  return (
    <section aria-labelledby="leave-org-title" className="flex flex-col gap-3 rounded-lg bg-muted/40 p-5">
      <h2 id="leave-org-title" className="text-base font-semibold">{uiFlows.members.leaveTitle}</h2>
      <p className="text-sm text-muted-foreground">{uiFlows.members.leaveDescription}</p>
      <Button type="button" variant="outline" className="self-start" onClick={() => { leave.reset(); setOpen(true) }}>{uiFlows.members.leave}</Button>
      <ConfirmDialog
        open={open}
        title={uiFlows.members.leaveConfirmTitle(orgName)}
        body={uiFlows.members.leaveConfirmBody}
        confirm={uiFlows.members.leaveConfirm}
        pending={leave.isPending}
        error={lastOwner ? new Error(uiFlows.members.lastOwner) : leave.error}
        onConfirm={() => leave.mutate()}
        onCancel={() => setOpen(false)}
      />
    </section>
  )
}

export function MembersPage({ orgId, orgSlug, orgName = '', actorRole, sites, currentUserId }: {
  orgId: number
  /** For the link to the invitations; without it the sentence stands alone. */
  orgSlug?: string
  orgName?: string
  actorRole: MemberRole
  sites: { id: number; name: string }[]
  currentUserId?: number
}) {
  const canManage = actorRole === 'owner' || actorRole === 'admin'
  const [notice, setNotice] = useState('')
  const members = useQuery({
    queryKey: ['members', orgId],
    enabled: canManage,
    queryFn: () => privateRequest<ListResponse<Member>>('GET', `/api/private/orgs/${orgId}/members`, { orgId }),
  })
  if (!canManage) {
    return (
      <Page title={pagesSettingsMembers.members.title} description={pagesSettingsMembers.members.description}>
        <p role="alert">{pagesSettingsMembers.members.unauthorized}</p>
        <LeaveOrganization orgId={orgId} orgName={orgName} />
      </Page>
    )
  }
  const list = members.data?.data ?? []
  const others = list.filter((member) => member.user_id !== currentUserId)
  return (
    <Page title={pagesSettingsMembers.members.title} description={pagesSettingsMembers.members.description}>
      <div className="flex flex-col gap-6">
        <Surface>
          <ErrorLine error={members.error} />
          {notice ? <Notice>{notice}</Notice> : null}
          <ul className="flex flex-col gap-6">
            {list.map((member) => (
              <MemberRow
                key={`${member.user_id}:${member.role}:${(member.site_ids ?? ['all']).join(',')}:${(member.capabilities ?? []).join(',')}`}
                member={member}
                isSelf={member.user_id === currentUserId}
                actorRole={actorRole}
                sites={sites}
                orgId={orgId}
                onSaved={(name) => setNotice(uiFlows.members.saved(name))}
                onRemoved={(name) => setNotice(uiFlows.members.removed(name))}
              />
            ))}
          </ul>
          {members.isSuccess && others.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              {uiFlows.members.empty}
              {orgSlug ? <> <Link className="font-medium text-foreground underline underline-offset-4" to="/app/$org/settings/invites" params={{ org: orgSlug }}>{uiFlows.members.emptyInvite}</Link></> : null}
            </p>
          ) : null}
        </Surface>
        <LeaveOrganization orgId={orgId} orgName={orgName} />
      </div>
    </Page>
  )
}

function invitationState(invitation: Invitation, now: number): 'pending' | 'accepted' | 'revoked' | 'expired' {
  if (invitation.accepted_at) return 'accepted'
  if (invitation.revoked_at) return 'revoked'
  return new Date(invitation.expires_at).getTime() <= now ? 'expired' : 'pending'
}

function formatDate(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleDateString(activeLocale(), { dateStyle: 'medium' })
}

export function InvitationsPage({ orgId, actorRole = 'viewer', sites = [], now = Date.now(), focusInvite = false }: {
  orgId: number
  actorRole?: MemberRole
  sites?: { id: number; name: string }[]
  now?: number
  /** Focus the email field on load (the command palette's "Invite member" action). */
  focusInvite?: boolean
}) {
  useEffect(() => {
    if (focusInvite) document.getElementById('invite-email')?.focus()
  }, [focusInvite])
  const queryClient = useQueryClient()
  const [latest, setLatest] = useState<{ answer: CreatedInvitation; address: string; replaces?: Invitation } | null>(null)
  const [notice, setNotice] = useState('')
  const linkBox = useRef<HTMLDivElement>(null)
  const [revoking, setRevoking] = useState<Invitation | null>(null)
  const [access, setAccess] = useState<MemberAccess>({ role: 'viewer', site_ids: null, capabilities: [] })
  const canManage = actorRole === 'owner' || actorRole === 'admin'
  const key = ['invitations', orgId]
  const invitations = useQuery({
    queryKey: key,
    queryFn: () => privateRequest<ListResponse<Invitation>>('GET', `/api/private/orgs/${orgId}/invitations`, { orgId }),
    enabled: canManage,
  })
  const createInvitation = (email: string, grant: MemberAccess) =>
    privateRequest<CreatedInvitation>('POST', `/api/private/orgs/${orgId}/invitations`, {
      orgId,
      body: { email, role: grant.role, site_ids: grant.site_ids, capabilities: grant.capabilities },
    })
  const list = invitations.data?.data ?? []
  const id = latest?.answer.id
  const row = id === undefined ? undefined : list.find((item) => item.id === id)
  const created = row && invitationState(row, now) !== 'pending' ? null : latest
  const passOn = created !== null && created.answer.email !== 'sent'
  useEffect(() => {
    if (created?.replaces) linkBox.current?.focus({ preventScroll: true })
    if (passOn || created?.replaces) linkBox.current?.scrollIntoView?.({ block: 'center' })
  }, [created, passOn])

  const settled = created !== null && id !== undefined && invitations.isSuccess && !invitations.isFetching
  const olderOpen = settled && list.some((item) => item.id < id && item.email.toLowerCase() === created.address.toLowerCase() && invitationState(item, now) === 'pending')
  const oldLinkDead = settled && list.some((item) => item.id === created.replaces?.id && invitationState(item, now) === 'revoked')
  const refresh = () => queryClient.invalidateQueries({ queryKey: key })
  const create = useMutation({
    mutationFn: (email: string) => createInvitation(email, access),
    onSuccess: (answer, address) => setLatest({ answer, address }),
    // Not returned: the form is free again without waiting for the list.
    onSettled: () => { void refresh() },
  })
  const revokeInvitation = (invitation: Invitation) => privateRequest<void>('DELETE', `/api/private/orgs/${orgId}/invitations/${invitation.id}`, { orgId })
  const revoke = useMutation({
    mutationFn: revokeInvitation,
    onSuccess: (_, invitation) => {
      setRevoking(null)
      setLatest((current) => current?.answer.id === invitation.id ? null : current)
      setNotice(uiFlows.invitations.revokedNotice(invitation.email))
      void refresh()
    },
  })
  // The person has the new link now. The server may have revoked the old one itself: then it is not found.
  const retire = async (invitation?: Invitation) => {
    if (!invitation || invitationState(invitation, now) === 'revoked') return
    await revokeInvitation(invitation).catch((error: unknown) => {
      if (!(error instanceof ApiProblem && error.status === 404)) throw error
    })
  }
  const resend = useMutation({
    mutationFn: async (invitation: Invitation) => {
      const answer = await createInvitation(invitation.email, { role: invitation.role, site_ids: invitation.site_ids ?? null, capabilities: invitation.capabilities ?? [] })
      setLatest({ answer, address: invitation.email, replaces: invitation })
      if (answer.email === 'sent') await retire(invitation)
    },
    onSettled: refresh,
  })
  const handOver = useMutation({ mutationFn: retire, onSettled: refresh })
  const resetFeedback = () => {
    setNotice('')
    if (create.isError) create.reset()
    if (resend.isError) resend.reset()
    if (revoke.isError) revoke.reset()
    if (handOver.isError) handOver.reset()
  }
  if (!canManage) return <p role="alert">{pagesSettingsMembers.invitations.unauthorized}</p>
  return (
    <Page title={pagesSettingsMembers.invitations.title} description={pagesSettingsMembers.invitations.description}>
      <div className="flex flex-col gap-6">
        <Surface>
          <form
            className="flex flex-col gap-5"
            onSubmit={(event) => {
              event.preventDefault()
              const form = event.currentTarget
              resetFeedback()
              setLatest(null)
              create.mutate(String(new FormData(form).get('email') ?? '').trim(), { onSuccess: () => form.reset() })
            }}
          >
            <Field data-invalid={Boolean(create.error) || undefined}>
              <FieldLabel htmlFor="invite-email">{pagesSettingsMembers.invitations.email}</FieldLabel>
              <Input
                id="invite-email"
                name="email"
                type="email"
                autoComplete="off"
                spellCheck={false}
                autoCapitalize="none"
                placeholder="teammate@example.com…"
                required
                aria-invalid={Boolean(create.error) || undefined}
                aria-describedby={create.error ? 'invite-email-error' : undefined}
              />
              {create.error ? <FieldError id="invite-email-error">{create.error.message}</FieldError> : null}
            </Field>
            <MemberAccessControls
              allowOwner={false}
              value={access}
              actorRole={actorRole}
              sites={sites}
              disabled={create.isPending}
              onChange={(changes) => setAccess((current) => ({ ...current, ...changes }))}
            />
            <Button className="self-start" type="submit" disabled={create.isPending}>{create.isPending ? uiFlows.common.saving : pagesSettingsMembers.invitations.invite}</Button>
          </form>
          {notice ? <Notice>{notice}</Notice> : null}
          {created ? <Notice>{[createdNotice(created.answer, created.address), oldLinkDead ? uiFlows.invitations.oldLink : '', olderOpen ? uiFlows.invitations.olderOpen : ''].filter(Boolean).join(' ')}</Notice> : null}
          {created ? (
            <div ref={linkBox} tabIndex={-1} role="group" aria-label={uiFlows.invitations.link} className="flex min-w-0 flex-wrap items-center gap-3">
              <InvitationLink answer={created.answer} onCopy={resetFeedback} onHandOver={() => handOver.mutate(created.replaces)} />
            </div>
          ) : null}
        </Surface>
        <Surface label={uiFlows.invitations.heading}>
          <h2 className="text-base font-semibold">{uiFlows.invitations.heading}</h2>
          <ErrorLine error={invitations.error || resend.error || handOver.error} />
          {invitations.isSuccess && list.length === 0 ? <p className="text-sm text-muted-foreground">{uiFlows.invitations.empty}</p> : null}
          <ul className="flex flex-col gap-2">
            {list.map((invitation) => {
              const state = invitationState(invitation, now)
              return (
                <li className="flex flex-wrap items-center justify-between gap-3" key={invitation.id}>
                  <div className="min-w-0 text-sm">
                    <p className="flex flex-wrap items-center gap-2">
                      <span className="break-all">{invitation.email} · {pagesSettingsMembers.roles[invitation.role]}</span>
                      <Badge variant={state === 'pending' ? 'secondary' : 'outline'}>{uiFlows.invitations[state]}</Badge>
                    </p>
                    <p className="text-xs text-muted-foreground">
                      {siteAccessLabel(invitation.site_ids)}
                      {invitation.capabilities?.length ? ` · ${invitation.capabilities.map(grantLabel).join(', ')}` : ''}
                      {state === 'pending' ? ` · ${uiFlows.invitations.expires(formatDate(invitation.expires_at))}` : ''}
                    </p>
                  </div>
                  <div className="flex flex-wrap gap-2">
                    {state === 'pending' || state === 'expired' ? (
                      <Button size="sm" variant="outline" aria-label={uiFlows.invitations.resendAria(invitation.email)} disabled={resend.isPending} onClick={() => { resetFeedback(); setLatest(null); resend.mutate(invitation) }}>
                        {uiFlows.invitations.resend}
                      </Button>
                    ) : null}
                    {state === 'pending' ? (
                      <Button size="sm" variant="outline" aria-label={uiFlows.invitations.revokeAria(invitation.email)} disabled={revoke.isPending} onClick={() => { resetFeedback(); setRevoking(invitation) }}>
                        {uiFlows.invitations.revoke}
                      </Button>
                    ) : null}
                  </div>
                </li>
              )
            })}
          </ul>
        </Surface>
      </div>
      <ConfirmDialog
        open={revoking !== null}
        title={uiFlows.invitations.revokeTitle(revoking?.email ?? '')}
        body={uiFlows.invitations.revokeBody}
        confirm={uiFlows.invitations.revokeConfirm}
        pending={revoke.isPending}
        error={revoke.error}
        onConfirm={() => { if (revoking) revoke.mutate(revoking) }}
        onCancel={() => setRevoking(null)}
      />
    </Page>
  )
}

function InvitationLink({ answer, onCopy, onHandOver }: { answer: CreatedInvitation; onCopy: () => void; onHandOver: () => void }) {
  const { copied, copy } = useCopyStatus()
  return (
    <>
      {answer.email !== 'sent' || copied === 'manual' ? (
        <code dir="ltr" className="min-w-0 basis-full break-all rounded-md bg-muted px-3 py-2 font-mono text-xs select-all">{answer.link}</code>
      ) : null}
      <Button className="self-start max-sm:min-h-11" variant="outline" onClick={async () => {
        onCopy()
        if (await copy(answer.link) && answer.email === 'not_configured') onHandOver()
      }}>{uiFlows.invitations.copyLink}</Button>
      {copied ? <span role="status" className="text-sm text-muted-foreground">{copied === 'yes' ? uiFlows.common.copied : uiFlows.common.copyManual}</span> : null}
    </>
  )
}
