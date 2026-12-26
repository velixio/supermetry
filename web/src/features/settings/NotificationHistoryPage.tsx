import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { OtherZone } from '@/components/TimesIn'
import { AlertTriangleIcon, BellOffIcon, CheckCircle2Icon, Clock3Icon, RotateCcwIcon } from 'lucide-react'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { IncidentList, useIncidents } from '@/features/apps/alerts/IncidentList'
import { formatInZone } from '@/features/apps/alerts/maintenance'
import { useLoadMore } from '@/lib/useLoadMore'
import { en } from '@/messages/en'
import { uiAlerts as t } from '@/messages/uiAlerts'
import { type DeliveryStatus, type HistoryFilters, useNotificationHistory, useRetryNotification } from './notificationHistoryApi'

/** Channel kinds as people write them; "none" marks a notice withheld by a silence. */
export const channelKindLabels: Record<string, string> = t.common.channelKind

const statusIcon = {
  pending: Clock3Icon,
  succeeded: CheckCircle2Icon,
  failed: AlertTriangleIcon,
  suppressed: BellOffIcon,
} as const

export function NotificationHistoryPage({ siteId, orgId, timezone, filters, onFilters }: {
  siteId: number
  orgId: number
  timezone: string
  filters: HistoryFilters
  onFilters: (filters: HistoryFilters) => void
}) {
  const history = useNotificationHistory(siteId, orgId, filters)
  const retry = useRetryNotification(siteId, orgId)
  const items = history.data?.data ?? []
  const { list, loadMore, loadMoreError, listError } = useLoadMore<HTMLOListElement>(history, items.length, JSON.stringify([siteId, filters]))
  const incidents = useIncidents(siteId, orgId, filters.alertId)

  return (
    <PageContainer width="narrow">
      <PageHeader title={en.notify.historyTitle} description={en.notify.historyDescription} />
      <section aria-label={t.history.filters} className="grid gap-3 rounded-lg bg-card p-4 sm:grid-cols-3">
        <label className="flex flex-col gap-1 text-sm font-medium">
          {t.history.status}
          <select className="max-sm:min-h-11 rounded-lg border border-input bg-background px-3" value={filters.status ?? ''} onChange={(event) => onFilters({ ...filters, status: event.target.value as DeliveryStatus || undefined })}>
            <option value="">{t.history.allStatuses}</option><option value="pending">{t.history.statuses.pending}</option><option value="succeeded">{t.history.statuses.succeeded}</option><option value="failed">{t.history.statuses.failed}</option><option value="suppressed">{t.history.statuses.suppressed}</option>
          </select>
        </label>
        <label className="flex flex-col gap-1 text-sm font-medium">
          {t.history.channel}
          <select className="max-sm:min-h-11 rounded-lg border border-input bg-background px-3" value={filters.channel ?? ''} onChange={(event) => onFilters({ ...filters, channel: event.target.value || undefined })}>
            <option value="">{t.history.allChannels}</option>{Object.entries(t.common.channelKind).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
          </select>
        </label>
        <label className="flex flex-col gap-1 text-sm font-medium">
          {t.history.alertId}
          <Input className="max-sm:min-h-11" min="1" placeholder={t.history.anyAlert} type="number" value={filters.alertId ?? ''} onChange={(event) => onFilters({ ...filters, alertId: event.target.value ? Number(event.target.value) : undefined })} />
        </label>
      </section>
      {listError || retry.error ? <p role="alert" className="text-sm text-destructive">{listError?.message ?? retry.error?.message}</p> : null}
      {history.isPending ? <p role="status" className="rounded-lg bg-card p-5 text-sm text-muted-foreground">{t.history.loading}</p> : null}
      {!history.isPending && items.length === 0 ? <p className="rounded-lg bg-card p-5 text-sm text-muted-foreground">{t.history.empty}</p> : null}
      {items.length > 0 || incidents.data?.data.length ? <OtherZone timeZone={timezone} /> : null}
      {incidents.data && incidents.data.data.length > 0 ? (
        <section aria-label={t.history.incidentsRegion} className="flex flex-col gap-3">
          <h2 className="text-sm font-medium">{t.history.incidentsOf(filters.alertId ?? 0)}</h2>
          <IncidentList incidents={incidents.data.data} timezone={timezone} />
        </section>
      ) : null}
      <ol ref={list} aria-label={t.history.deliveries} className="flex flex-col gap-3">
        {items.map((item) => {
          const Icon = statusIcon[item.status]
          // The row of a silence has no channel: its status says all, and the server puts an English word before the reason.
          const silenced = item.channel_kind === 'none'
          const errorText = silenced ? item.error_text?.replace(/^silenced(: )?/, '') : item.error_text
          return (
            <li key={item.id} tabIndex={-1} className="grid gap-3 rounded-lg bg-card p-4 outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50 md:grid-cols-[minmax(0,1fr)_auto] md:items-center">
              <div className="min-w-0 space-y-2">
                <div className="flex flex-wrap items-center gap-2">
                  <Badge variant={item.status === 'failed' ? 'destructive' : 'secondary'} className="gap-1 capitalize"><Icon aria-hidden className="size-3.5" />{t.history.statuses[item.status].toLocaleLowerCase()}</Badge>
                  {silenced ? null : <>
                    <span className="font-medium">{item.channel_name}</span>
                    <span className="text-sm text-muted-foreground">{channelKindLabels[item.channel_kind] ?? item.channel_kind}</span>
                  </>}
                </div>
                {item.source === 'issue_webhook' ? (
                  <p className="text-sm text-muted-foreground">{t.history.issueWebhook} · {t.history.notDelivered(item.events ?? 1)} · {t.history.since(formatInZone(new Date(item.created_at), timezone))} · {t.history.lastFailure(formatInZone(new Date(item.last_attempt_at ?? item.fired_at), timezone))}</p>
                ) : (
                  <p className="text-sm text-muted-foreground"><button type="button" className="underline" onClick={() => onFilters({ ...filters, alertId: item.alert_id })}>{t.history.alert(item.alert_id)}</button> · {t.history.attempts(item.attempts)} · {t.history.fired(formatInZone(new Date(item.fired_at), timezone))}</p>
                )}
                {errorText ? (
                  <p className="break-words text-sm text-destructive">
                    {(item.recipients_total ?? 0) > 1 ? `${t.history.recipientsFailed(item.recipients_failed ?? 0, item.recipients_total ?? 0)} · ` : ''}{errorText}
                  </p>
                ) : null}
              </div>
              {item.status === 'failed' && item.source !== 'issue_webhook' ? <Button className="max-sm:min-h-11" variant="outline" disabled={retry.isPending} onClick={() => retry.mutate(item.id)}><RotateCcwIcon aria-hidden />{t.history.retry}</Button> : null}
            </li>
          )
        })}
      </ol>
      {history.hasNextPage ? (
        <div className="flex flex-col gap-2">
          {loadMoreError ? <p role="alert" className="text-sm text-destructive">{loadMoreError.message}</p> : null}
          <Button type="button" variant="outline" className="self-start max-sm:min-h-11" aria-disabled={history.isFetchingNextPage} onClick={() => void loadMore()}>{history.isFetchingNextPage ? t.history.loadingMore : t.history.loadMore}</Button>
        </div>
      ) : null}
    </PageContainer>
  )
}
