import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import { ConfirmDangerDialog } from '@/components/ConfirmDangerDialog'
import { Flag } from '@/components/Flag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent,
  AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { BrowserLabel } from '@/components/visitor/BrowserLabel'
import { countryName, normalizeCountryCode } from '@/lib/country'

import { InfoTip } from '@/components/InfoTip'
import { privateRequest, type ListResponse } from './privateApi'
import { activeLocale } from '@/lib/i18n/intl'
import { uiAccount } from '@/messages/uiAccount'

type AccountSession = {
  ID: string
  CreatedAt?: string
  LastSeenAt?: string
  DeviceLabel?: string
  IPAddress?: string
  CountryCode?: string
  Browser?: string
  Current?: boolean
}

function timestamp(value?: string): Date | undefined {
  if (!value) return undefined
  const date = new Date(value)
  return Number.isFinite(date.getTime()) && date.getUTCFullYear() > 1 ? date : undefined
}

function SessionTime({ value }: { value?: string }) {
  const date = timestamp(value)
  if (!date) return <span className="text-muted-foreground">{uiAccount.sessions.unknown}</span>
  const local = date.toLocaleString(activeLocale(), {
    year: 'numeric', month: 'short', day: 'numeric',
    hour: 'numeric', minute: '2-digit', second: '2-digit', timeZoneName: 'short',
  })
  const exact = `${local} (${date.toISOString()})`
  return <time dateTime={date.toISOString()} title={exact} aria-label={exact}>{local}</time>
}

function SessionCountry({ code = '' }: { code?: string }) {
  const normalized = normalizeCountryCode(code)
  const name = countryName(code)
  if (!normalized || normalized === 'ZZ' || name === 'Unknown') return <span className="text-muted-foreground">{uiAccount.sessions.unknown}</span>
  return <span className="flex items-center gap-2"><Flag code={normalized} /><span>{name} ({normalized})</span></span>
}

const sessionsKey = ['sessions']

export function AccountSessionsPage() {
  const queryClient = useQueryClient()
  const [confirmOthers, setConfirmOthers] = useState(false)
  const sessions = useQuery({
    queryKey: sessionsKey,
    queryFn: () => privateRequest<ListResponse<AccountSession>>('GET', '/api/private/me/sessions'),
  })
  const revoke = useMutation({
    mutationFn: (id: string) => privateRequest<void>('DELETE', `/api/private/me/sessions/${encodeURIComponent(id)}`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: sessionsKey }),
  })
  const revokeOthers = useMutation({
    mutationFn: () => privateRequest<void>('DELETE', '/api/private/me/sessions'),
    onSuccess: async () => {
      setConfirmOthers(false)
      await queryClient.invalidateQueries({ queryKey: sessionsKey })
    },
  })
  const ordered = [...(sessions.data?.data ?? [])].sort((a, b) =>
    Number(Boolean(b.Current)) - Number(Boolean(a.Current)) ||
    (timestamp(b.LastSeenAt)?.getTime() ?? 0) - (timestamp(a.LastSeenAt)?.getTime() ?? 0) ||
    (timestamp(b.CreatedAt)?.getTime() ?? 0) - (timestamp(a.CreatedAt)?.getTime() ?? 0),
  )
  const otherSessionCount = ordered.filter(session => !session.Current).length

  return (
    <PageContainer width="narrow" className="max-w-3xl">
      <PageHeader title={uiAccount.sessions.title} />
      <section aria-label={uiAccount.sessions.sectionLabel} className="min-w-0 rounded-lg bg-card p-4 text-card-foreground">
        <div className="mb-4 flex items-center justify-between gap-3">
          <InfoTip label={uiAccount.sessions.title}>{uiAccount.sessions.note}</InfoTip>
          <Button className="shrink-0 max-md:min-h-11" variant="secondary" size="sm" disabled={!sessions.isSuccess || otherSessionCount === 0 || revokeOthers.isPending} onClick={() => setConfirmOthers(true)}>
            {uiAccount.sessions.signOutAll}
          </Button>
        </div>
        <AlertDialog open={confirmOthers} onOpenChange={open => { if (!revokeOthers.isPending) setConfirmOthers(open) }}>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>{uiAccount.sessions.signOutAllTitle}</AlertDialogTitle>
              <AlertDialogDescription>{uiAccount.sessions.signOutBody(otherSessionCount)}</AlertDialogDescription>
              {revokeOthers.isError && <p role="alert" className="text-sm text-destructive">{uiAccount.sessions.signOutFailed}</p>}
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel disabled={revokeOthers.isPending}>{uiAccount.sessions.cancel}</AlertDialogCancel>
              <AlertDialogAction variant="destructive" disabled={revokeOthers.isPending} onClick={(event) => { event.preventDefault(); revokeOthers.mutate() }}>
                {revokeOthers.isPending ? uiAccount.sessions.signingOut : uiAccount.sessions.signOutOthers}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
        {sessions.isPending && <p role="status">{uiAccount.sessions.loading}</p>}
        {sessions.isError && <div role="alert" className="flex flex-wrap items-center gap-3"><p>{uiAccount.sessions.loadFailed}</p><Button variant="outline" size="sm" onClick={() => void sessions.refetch()}>{uiAccount.sessions.tryAgain}</Button></div>}
        {sessions.isSuccess && ordered.length === 0 && <p className="text-sm text-muted-foreground">{uiAccount.sessions.none}</p>}
        <ul aria-label={uiAccount.sessions.listLabel}>
          {ordered.map((session) => (
            <li key={session.ID} className="min-w-0 py-4 first:pt-0 last:pb-0">
              <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-center gap-3 text-sm font-medium [&>span:first-child]:whitespace-normal">
                    <BrowserLabel value={session.Browser || uiAccount.sessions.unknownBrowser} />
                    {session.Current && <Badge variant="secondary">{uiAccount.sessions.current}</Badge>}
                  </div>
                  {session.DeviceLabel?.trim() && session.DeviceLabel.trim().toLowerCase() !== (session.Browser?.trim() || uiAccount.sessions.unknownBrowser).toLowerCase() && (
                    <p className="mt-1 break-words text-sm text-muted-foreground">{session.DeviceLabel.trim()}</p>
                  )}
                </div>
                <ConfirmDangerDialog
                  trigger={<Button size="sm" variant="secondary" className="max-md:min-h-11" disabled={!session.ID} aria-label={session.Current ? uiAccount.sessions.revokeCurrent : uiAccount.sessions.revokeAria(session.Browser || uiAccount.sessions.unknownBrowser.toLowerCase(), session.IPAddress ?? '')}>{uiAccount.sessions.revoke}</Button>}
                  title={session.Current ? uiAccount.sessions.revokeCurrentTitle : uiAccount.sessions.revokeTitle(session.Browser || uiAccount.sessions.unknownBrowser, session.IPAddress ?? '')}
                  description={session.Current ? uiAccount.sessions.revokeCurrentBody : uiAccount.sessions.revokeBody}
                  confirmLabel={revoke.isPending ? uiAccount.sessions.revoking : uiAccount.sessions.revokeConfirm}
                  showError
                  onConfirm={() => revoke.mutateAsync(session.ID).catch(() => { throw new Error(uiAccount.sessions.revokeFailed) })}
                />
              </div>
              <dl className="grid min-w-0 grid-cols-1 gap-x-6 gap-y-3 text-sm sm:grid-cols-2 lg:grid-cols-4">
                <div className="min-w-0"><dt className="mb-0.5 text-xs text-muted-foreground">{uiAccount.sessions.ip}</dt><dd className="break-all">{session.IPAddress || <span className="text-muted-foreground">{uiAccount.sessions.unknown}</span>}</dd></div>
                <div className="min-w-0"><dt className="mb-0.5 text-xs text-muted-foreground">{uiAccount.sessions.country}</dt><dd><SessionCountry code={session.CountryCode} /></dd></div>
                <div><dt className="mb-0.5 text-xs text-muted-foreground">{uiAccount.sessions.created}</dt><dd><SessionTime value={session.CreatedAt} /></dd></div>
                <div><dt className="mb-0.5 text-xs text-muted-foreground">{uiAccount.sessions.lastActive}</dt><dd><SessionTime value={session.LastSeenAt} /></dd></div>
              </dl>
            </li>
          ))}
        </ul>
      </section>
    </PageContainer>
  )
}
