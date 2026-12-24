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
  const remove = useMutation({
    mutationFn: (id: number) => privateRequest<void>('DELETE', `${path}/${id}`, { orgId }),
    onSuccess: refresh,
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
                    {own ? <span className="text-sm text-muted-foreground">{own.last_sent_at ? t.lastSent(fmt.date(own.last_sent_at, timezone)) : t.notSent}</span> : null}
                  </div>
                  {/* One button for both states, so that the focus stays on it. */}
                  <Button
                    size="sm"
                    variant="secondary"
                    aria-disabled={busy || undefined}
                    onClick={() => { if (busy) return; if (own) remove.mutate(own.id); else subscribe.mutate(cadence) }}
                  >
                    {own ? t.unsubscribeNamed[cadence] : t.subscribe[cadence]}
                  </Button>
                </li>
              )
            })}
          </ul>
          {others.length ? <>
            <h2 className="text-sm font-medium">{t.others}</h2>
            <ul className="flex flex-col gap-2">
              {others.map((report) => {
                const name = report.email || t.otherMember
                return (
                  <li className="flex flex-wrap items-center justify-between gap-2" key={report.id}>
                    <span className="min-w-0 text-sm wrap-anywhere">
                      {name} · {t.cadences[report.cadence]}{report.last_sent_at ? ` · ${t.lastSent(fmt.date(report.last_sent_at, timezone))}` : ''}
                    </span>
                    <Button size="sm" variant="secondary" aria-disabled={busy || undefined} aria-label={t.removeNamed(name, t.cadences[report.cadence])} onClick={() => { if (!busy) remove.mutate(report.id) }}>{t.remove}</Button>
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
