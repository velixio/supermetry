import { useQuery } from '@tanstack/react-query'
import { CircleAlertIcon, ClockIcon } from 'lucide-react'
import type { ReactNode } from 'react'

import { OtherZone } from '@/components/TimesIn'
import { Button } from '@/components/ui/button'
import type { components } from '@/lib/api.gen'
import { fmt } from '@/lib/format'
import { detailRetention } from '@/messages/detailRetention'
import { shell } from '@/messages/shell'

import { privateRequest } from './privateApi'

export type DetailRemovalStatus = components['schemas']['DetailRemovalStatus']
export type RetentionSite = { id: number; retention_days: number; timezone: string; is_demo?: boolean } & Pick<components['schemas']['Site'], 'detail_retention' | 'detail_removal_starts_at' | 'detail_available_from'>

export const detailRemovalKey = (siteId: number) => ['detail-removal', siteId]

/** What a person has to know before details are deleted. Without `days` the project keeps everything for ever. */
export function removalPoints(days: number): string[] {
  const t = detailRetention.confirm
  return [detailRetention.totalsHint, t.export, days ? t.works(days) : t.worksForever, t.wait, t.longer, t.late, t.other, t.stays]
}

type ReasonText = keyof typeof detailRetention.reasons
const sameText: Record<string, ReasonText> = {
  purge_open: 'request_open', erasure_open: 'request_open', purge_failed: 'request_failed', erasure_failed: 'request_failed',
  totals_changed: 'failed', mark_missing: 'failed', days_overdue: 'failed',
}
/** A code of a newer server is shown as an error, with the code. */
function reasonKey(reason: string): ReasonText {
  return sameText[reason] ?? (reason in detailRetention.reasons ? reason as ReasonText : 'failed')
}

/** These hold only single days. The others stop the deletion for the project. */
const someDays = new Set<ReasonText>(['totals_differ', 'reports_differ', 'request_failed', 'held_by_setting', 'day_waits'])
/** These end by themselves. For the others somebody has to do something. */
const passing = new Set<ReasonText>(['waits_again', 'update_recent', 'update_running', 'request_open', 'held_by_setting', 'day_waits'])

function Command({ text, children }: { text: string; children: string }) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <p>{text}</p>
      <pre dir="ltr" className="rounded-md bg-background p-2 text-xs wrap-anywhere whitespace-pre-wrap text-foreground select-all"><code>{children}</code></pre>
    </div>
  )
}

function Days({ title, hint, total, children, shown }: { title: string; hint?: string; total: number; shown: number; children: ReactNode }) {
  return (
    <details className="group">
      <summary className="cursor-pointer rounded-sm py-1 font-medium focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none max-sm:py-2.5">{title}: {fmt.full(total)}</summary>
      {hint ? <p className="mt-1 text-muted-foreground">{hint}</p> : null}
      <ul className="mt-2 flex max-h-72 flex-col gap-2 overflow-y-auto" tabIndex={0} aria-label={title}>{children}</ul>
      {total > shown ? <p className="mt-2 text-muted-foreground">{detailRetention.status.more(fmt.full(total - shown))}</p> : null}
    </details>
  )
}

/** How far the deletion of older details is, and plainly why nothing is deleted when it waits. */
export function DetailRemoval({ site, orgId, now = Date.now() }: { site: RetentionSite; orgId: number; now?: number }) {
  const t = detailRetention.status
  const status = useQuery({
    queryKey: detailRemovalKey(site.id),
    queryFn: ({ signal }) => privateRequest<DetailRemovalStatus>('GET', `/api/private/sites/${site.id}/detail-removal`, { orgId, signal }),
    staleTime: 30_000,
  })
  const deletes = site.detail_retention === 'totals' && site.retention_days > 0
  if (status.isPending) return deletes ? <p role="status" className="text-sm text-muted-foreground">{t.loading}</p> : null
  if (status.isError) {
    return (
      <div role="status" className="flex flex-wrap items-center gap-3 text-sm text-muted-foreground">
        <p>{t.failed}</p>
        <Button type="button" size="sm" variant="outline" onClick={() => void status.refetch()}>{shell.errorState.retry}</Button>
      </div>
    )
  }
  const { data } = status
  const { days } = data
  if (!deletes && !data.recording_deletions_pending && days.marked + days.deleting + days.finished === 0) return null

  const day = (value: string) => fmt.date(value, site.timezone)
  const moment = (value: string) => fmt.dateTime(value, site.timezone)
  const starts = deletes && site.detail_removal_starts_at && Date.parse(site.detail_removal_starts_at) > now ? site.detail_removal_starts_at : undefined
  // With "keep", only days that were marked before can wait.
  const reasons = deletes ? data.reasons : days.marked > 0 ? ['held_by_setting'] : []
  const all = [...new Set(reasons.map(reasonKey))]
  const keys = all.includes('many_days_differ') ? all.filter((key) => key !== 'totals_differ') : all
  // Days that are marked already are still deleted.
  const goingOn = days.marked + days.deleting > 0
  const stopped = Boolean(starts) || keys.some((key) => !someDays.has(key) && !(key === 'many_days_differ' && goingOn))
  // The same limit as in the job, which then waits as if it ran for the first time.
  const longStop = !keys.includes('waits_again') && data.last_run_at !== undefined && now - Date.parse(data.last_run_at) > 24 * 3_600_000
  const needsSomebody = keys.some((key) => !passing.has(key))
  const goesOn = keys.includes('paused') || keys.includes('restored')
  const heading = stopped ? t.stopped : keys.length > 0 ? t.partly : t.running
  const project = data.paused_for === 'project' ? ` ${site.id}` : ''
  const facts: [string, string | undefined][] = [
    [t.available, site.detail_available_from ? day(site.detail_available_from) : undefined],
    [t.finished, days.finished ? fmt.full(days.finished) : undefined],
    [t.marked, days.marked ? fmt.full(days.marked) : undefined],
    [t.deleting, days.deleting ? fmt.full(days.deleting) : undefined],
    [t.next, deletes && !stopped && data.next_deletion_at ? moment(data.next_deletion_at) : undefined],
    [t.lastRun, deletes ? data.last_run_at ? moment(data.last_run_at) : t.never : undefined],
  ]
  const Icon = needsSomebody ? CircleAlertIcon : ClockIcon

  return (
    <div className="flex min-w-0 flex-col gap-3 text-sm">
      {keys.length === 0 && !starts ? deletes ? <p role="status" className="font-medium">{heading}</p> : null : (
        <div role="status" className="flex min-w-0 flex-col gap-2 rounded-md bg-muted/50 p-3">
          <p className="flex items-start gap-2 font-medium"><Icon aria-hidden="true" className={`mt-0.5 size-4 shrink-0 ${needsSomebody ? 'text-destructive' : 'text-muted-foreground'}`} />{heading}</p>
          <ul className="flex list-disc flex-col gap-2 ps-6 text-muted-foreground">
            {starts ? <li>{t.switchBack(day(starts))}</li> : null}
            {keys.map((key) => (
              <li key={key} className="wrap-anywhere">
                {detailRetention.reasons[key]}
                {key === 'waits_again' && data.waits_until ? ` ${t.until(day(data.waits_until))}` : null}
                {key === 'not_running' && longStop ? ` ${t.longStop}` : null}
                {key === 'failed' ? <> (<code dir="ltr">{reasons.filter((reason) => reasonKey(reason) === 'failed').join(', ')}</code>)</> : null}
                {(key === 'paused' || key === 'restored') && data.server?.paused_by ? <> {t.pausedBy(data.server.paused_by)}</> : null}
                {key === 'older_server' && data.server?.older_seen_at && data.server.older_connections.length > 0
                  ? <> {t.connections(moment(data.server.older_seen_at), data.server.older_connections.map((name) => name || t.unnamed).join(', '))}</> : null}
              </li>
            ))}
          </ul>
          {needsSomebody && !data.server ? <p>{t.askAdmin}</p> : null}
          {goesOn ? <Command text={t.goOn}>{`supermetry detail-removal continue${project}`}</Command>
            : needsSomebody ? <Command text={t.command}>{`supermetry detail-removal status ${site.id}`}</Command> : null}
        </div>
      )}
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 max-sm:grid-cols-1 max-sm:gap-y-0">
        {facts.filter(([, value]) => value).map(([label, value]) => (
          <div key={label} className="contents"><dt className="text-muted-foreground">{label}</dt><dd className="tabular-nums max-sm:mb-2">{value}</dd></div>
        ))}
      </dl>
      {data.recording_deletions_pending ? <p role="status" className="wrap-anywhere">{t.recordingsPending}</p> : null}
      <OtherZone timeZone={site.timezone} />
      {deletes && data.kept_total > 0 ? (
        <Days title={t.kept} total={data.kept_total} shown={data.kept.length}>
          {data.kept.map((kept) => (
            <li key={kept.day}>
              <span className="font-medium">{day(kept.day)}</span>{' '}
              <span className="text-muted-foreground">
                {kept.accepted ? t.accepted : detailRetention.reasons[reasonKey(kept.reason)]}
                {kept.late_events && !kept.accepted ? ` ${!kept.can_count ? t.lateOver : !kept.count_until ? t.lateOpen : Date.parse(kept.count_until) > now ? t.lateUntil(moment(kept.count_until)) : t.lateWaits}` : null}
              </span>
            </li>
          ))}
        </Days>
      ) : null}
      {data.waiting_total > 0 ? (
        <Days title={t.waiting} hint={t.waitingHint} total={data.waiting_total} shown={data.waiting.length}>
          {data.waiting.map((waiting) => <li key={waiting.day}><span className="font-medium">{day(waiting.day)}</span> <span className="text-muted-foreground">{t.waitingSince(moment(waiting.since))}</span></li>)}
        </Days>
      ) : null}
      {data.came_back.length > 0 ? (
        <Days title={t.cameBack} total={data.came_back.length} shown={data.came_back.length}>
          {data.came_back.map((back) => <li key={back.day}><span className="font-medium">{day(back.day)}</span> <span className="text-muted-foreground">{t.cameBackRows(fmt.full(back.rows), moment(back.at))}</span></li>)}
        </Days>
      ) : null}
    </div>
  )
}
