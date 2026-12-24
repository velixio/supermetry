import { InfoTip } from '@/components/InfoTip'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { useLoadMore } from '@/lib/useLoadMore'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { useAppAssignees, useIssueActivity, type AppIssueActivity } from './api'
import { minuteInZone } from './format'
import { issueStatusLabel, priorityLabel } from './labels'

type Data = Record<string, unknown>

const text = (value: unknown) => (typeof value === 'string' || typeof value === 'number' ? String(value) : '')

/** One sentence per activity kind; details come from the row's data. */
export function describeActivity(a: AppIssueActivity, nameOf: (id: unknown) => string, timezone: string): string {
  const d = (a.data ?? {}) as Data
  const m = t.activity.kinds
  switch (a.kind) {
    case 'status': return m.status(issueStatusLabel(text(d.from)), issueStatusLabel(text(d.to)), d.resolved_in_release ? text(d.resolved_in_release) : null, Boolean(d.resolved_next))
    case 'assigned': return m.assigned(nameOf(d.assignee))
    case 'unassigned': return m.unassigned
    case 'priority': return m.priority(priorityLabel(text(d.from)), priorityLabel(text(d.to)))
    case 'snoozed': return m.snoozed(d.until ? minuteInZone(text(d.until), timezone) : null, d.events ? text(d.events) : null, d.users ? text(d.users) : null)
    case 'archived': return d.archived === false ? m.unarchived : m.archived
    case 'escalated': return m.escalated
    case 'commented': return m.commented
    case 'merged': return d.into ? m.mergedInto(text(d.into)) : m.mergedSources(Array.isArray(d.sources) ? d.sources.length : null)
    case 'unmerged': return d.from ? m.unmergedFrom(text(d.from)) : m.unmergedSources(Array.isArray(d.sources) ? d.sources.length : null)
    case 'github_linked': return d.url ? m.githubLinked(text(d.url)) : m.githubUnlinked
    case 'regressed': return d.release ? m.regressedIn(text(d.release)) : m.regressed
    case 'first_seen': return d.release ? m.firstSeenIn(text(d.release)) : m.firstSeen
    default: return a.kind
  }
}

export function IssueActivity({ siteId, timezone, issueId }: { siteId: number; timezone: string; issueId: number }) {
  const activity = useIssueActivity(siteId, issueId)
  const members = useAppAssignees(siteId)
  const nameOf = (id: unknown) => members.data?.members.find((m) => m.user_id === id)?.name || t.activity.teammate
  const rows = activity.data?.pages.flatMap((page) => page.activity) ?? []
  const { list, loadMore, loadMoreError, listError } = useLoadMore<HTMLOListElement>(activity, rows.length, JSON.stringify([siteId, issueId]))
  return (
    <Card>
      <CardHeader><CardTitle>{t.activity.title} <InfoTip label={t.activity.about}>{t.activity.tip}</InfoTip></CardTitle></CardHeader>
      <CardContent>
        {activity.isPending ? <p role="status" className="text-sm text-muted-foreground">{t.activity.loading}</p> : null}
        {listError ? <p role="alert" className="text-sm text-destructive">{listError.message}</p> : null}
        {activity.isSuccess && rows.length === 0 ? <p className="text-sm text-muted-foreground">{t.activity.empty}</p> : null}
        <ol ref={list} aria-label={t.activity.timeline} className="flex flex-col gap-2">
          {rows.map((a) => (
            <li key={a.id} tabIndex={-1} className="flex flex-wrap items-baseline gap-x-2 rounded-sm text-sm outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50">
              <time dateTime={a.at} className="tabular-nums text-xs text-muted-foreground">{minuteInZone(a.at, timezone)}</time>
              <span className="wrap-anywhere"><strong className="font-medium">{a.actor_name || t.activity.system}</strong> {describeActivity(a, nameOf, timezone)}</span>
            </li>
          ))}
        </ol>
        {activity.hasNextPage ? (
          <div className="mt-3 flex flex-col gap-2">
            {loadMoreError ? <p role="alert" className="text-sm text-destructive">{loadMoreError.message}</p> : null}
            <Button type="button" size="sm" variant="outline" className="self-start" aria-disabled={activity.isFetchingNextPage} onClick={() => void loadMore()}>{activity.isFetchingNextPage ? t.activity.loading : t.activity.loadOlder}</Button>
          </div>
        ) : null}
      </CardContent>
    </Card>
  )
}
