import { useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'

import { ErrorState } from '@/components/ErrorState'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { fmt } from '@/lib/format'
import { useMe } from '@/lib/me'
import { toastError } from '@/lib/toastError'
import { pagesSettingsSite } from '@/messages/pagesSettingsSite'

import { privateRequest } from './privateApi'

type Cadence = 'weekly' | 'monthly'
type Report = { id: number; user_id: number; cadence: Cadence; last_sent_at?: string; email?: string }
type ReportList = { data: Report[]; mail_enabled?: boolean }

const cadences: Cadence[] = ['weekly', 'monthly']

export function ReportsPage({ siteId, orgId, timezone }: { siteId: number; orgId: number; timezone: string }) {
  const t = pagesSettingsSite.reports
  const queryClient = useQueryClient()
  const me = useMe().data?.user
  const key = ['reports', siteId]
  const path = `/api/private/sites/${siteId}/reports`
  const reports = useQuery({ queryKey: key, queryFn: () => privateRequest<ReportList>('GET', path, { orgId }) })
  const refresh = () => queryClient.invalidateQueries({ queryKey: key })
  const subscribe = useMutation({
    mutationFn: (cadence: Cadence) => privateRequest<void>('POST', path, { orgId, body: { cadence } }),
    onSuccess: refresh,
    onError: toastError,
  })
  const [removed, setRemoved] = useState<number[]>([])
  // The list in memory still has the people who were removed here: take them out when the page is left.
  const forget = useRef(() => {})
  forget.current = () => {
    if (!removed.length) return
    queryClient.setQueryData<ReportList>(key, (old) => old && { ...old, data: old.data.filter((report) => !removed.includes(report.id)) })
    void queryClient.invalidateQueries({ queryKey: key, refetchType: 'none' })
  }
  const left = useRef(false)
  useEffect(() => {
    left.current = false
    return () => { left.current = true; forget.current() }
  }, [])
  const remove = useMutation({
    mutationFn: (report: Report) => privateRequest<void>('DELETE', `${path}/${report.id}`, { orgId }),
    // The row of another person stays until the list is loaded again: the focus keeps its place, and the
    // second click of a double click does not reach the next person. After leaving, that row is gone; a list that
    // was opened again before the answer is loaded once more.
    onSuccess: (_, report) => left.current || report.user_id === me?.id ? refresh() : (
      setRemoved((ids) => [...ids, report.id]),
      queryClient.invalidateQueries({ queryKey: key, refetchType: 'none' })
    ),
    onError: toastError,
  })
  const busy = subscribe.isPending || remove.isPending
  const list = reports.data?.data ?? []
  const others = list.filter((report) => report.user_id !== me?.id)

  return (
    <PageContainer width="narrow">
      <PageHeader title={t.title} />
      <section className="flex flex-col gap-4 rounded-lg bg-card p-4 text-card-foreground">
        {reports.isError ? <ErrorState detail={reports.error.message} onRetry={() => void reports.refetch()} />
        : !reports.data || !me ? <p role="status" className="text-sm text-muted-foreground">{t.loading}</p>
        : <>
          {reports.data.mail_enabled === false ? (
            <Alert><AlertDescription>
              <p>{t.noMail} {me.instance_admin ? <Link to="/app/admin/email" className="font-medium text-foreground underline underline-offset-4">{t.mailSettings}</Link> : t.askAdmin}</p>
            </AlertDescription></Alert>
          ) : null}
          <p className="text-sm text-muted-foreground">{t.recipient(me.email)}</p>
          <ul className="flex flex-col gap-3">
            {cadences.map((cadence) => {
              const own = list.find((report) => report.user_id === me.id && report.cadence === cadence)
              return (
                <li className="flex flex-wrap items-center justify-between gap-2" key={cadence}>
                  <div className="flex min-w-0 flex-col">
                    <span className="text-sm font-medium">{t.cadences[cadence]}</span>
                    <span className="text-sm text-muted-foreground">{t.schedule[cadence](timezone)}</span>
                    <span aria-live="polite" className="text-sm text-muted-foreground">
                      {own ? `${t.subscribed} · ${own.last_sent_at ? t.lastSent(fmt.date(own.last_sent_at, timezone)) : t.notSent}` : t.notSubscribed}
                    </span>
                  </div>
                  {/* Both buttons keep their place and meaning, so that a double click cannot undo itself and the focus stays. */}
                  <div className="flex flex-wrap gap-2">
                    <Button size="sm" variant="secondary" aria-disabled={busy || Boolean(own) || undefined} onClick={() => { if (!busy && !own) subscribe.mutate(cadence) }}>
                      {t.subscribe[cadence]}
                    </Button>
                    <Button size="sm" variant="ghost" aria-disabled={busy || !own || undefined} onClick={() => { if (!busy && own) remove.mutate(own) }}>
                      {t.unsubscribeNamed[cadence]}
                    </Button>
                  </div>
                </li>
              )
            })}
          </ul>
          {others.length ? <>
            <h2 className="text-sm font-medium">{t.others}</h2>
            <ul className="flex flex-col gap-2">
              {others.map((report) => {
                const name = report.email || t.otherMember
                const gone = removed.includes(report.id)
                return (
                  <li className="flex flex-wrap items-center justify-between gap-2" key={report.id}>
                    <span aria-live="polite" className="min-w-0 text-sm wrap-anywhere">
                      {[name, t.cadences[report.cadence], gone ? t.removed : report.last_sent_at ? t.lastSent(fmt.date(report.last_sent_at, timezone)) : ''].filter(Boolean).join(' · ')}
                    </span>
                    <Button size="sm" variant="secondary" aria-disabled={busy || gone || undefined} aria-label={t.removeNamed(name, t.cadences[report.cadence])} onClick={() => { if (!busy && !gone) remove.mutate(report) }}>{t.remove}</Button>
                  </li>
                )
              })}
            </ul>
          </> : null}
        </>}
      </section>
    </PageContainer>
  )
}
