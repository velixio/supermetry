import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { minuteInZone, safeGitHubUrl } from './format'
import { useAppAssignees, useUpdateIssue, type AppIssueDetailData } from './api'

const selectClass = 'h-9 min-w-0 rounded-lg border border-input bg-background px-2 text-sm disabled:opacity-50'

const HOUR = 3_600_000
type SnoozeKey = keyof typeof t.workflow.snoozes
// The labels are in the catalogue under the same keys.
const SNOOZES: Record<SnoozeKey, (now: number) => { until?: string; events?: number; users?: number }> = {
  '1h': (now) => ({ until: new Date(now + HOUR).toISOString() }),
  '1d': (now) => ({ until: new Date(now + 24 * HOUR).toISOString() }),
  '1w': (now) => ({ until: new Date(now + 168 * HOUR).toISOString() }),
  e100: () => ({ events: 100 }),
  u10: () => ({ users: 10 }),
}

/** Assignee, priority and snooze controls. Viewers see the values but cannot change them. */
export function IssueWorkflow({ siteId, timezone, issue, canEdit }: { siteId: number; timezone: string; issue: AppIssueDetailData; canEdit: boolean }) {
  const update = useUpdateIssue(siteId, issue.id)
  const assignees = useAppAssignees(siteId)
  const members = assignees.data?.members ?? []
  const known = members.some((m) => m.user_id === issue.assignee_user_id)
  const closed = issue.status === 'archived'
  return (
    <Card>
      <CardHeader><CardTitle className="text-base">{t.workflow.title}</CardTitle></CardHeader>
      <CardContent className="flex flex-wrap items-center gap-4 text-sm">
        <label className="flex max-w-full items-center gap-2">
          <span className="text-muted-foreground">{t.workflow.assignee}</span>
          <select className={selectClass} aria-label={t.workflow.assignee} disabled={!canEdit || update.isPending} value={issue.assignee_user_id ?? 0}
            onChange={(event) => update.mutate({ assignee: Number(event.target.value) })}>
            <option value={0}>{t.common.unassigned}</option>
            {issue.assignee_user_id && !known ? <option value={issue.assignee_user_id}>{issue.assignee_name || t.workflow.formerMember}</option> : null}
            {members.map((m) => <option key={m.user_id} value={m.user_id}>{m.name}</option>)}
          </select>
        </label>
        <label className="flex max-w-full items-center gap-2">
          <span className="text-muted-foreground">{t.workflow.priority}</span>
          <select className={selectClass} aria-label={t.workflow.priority} disabled={!canEdit} value={issue.priority}
            onChange={(event) => update.mutate({ priority: event.target.value as 'high' | 'medium' | 'low' })}>
            <option value="high">{t.common.priority.high}</option><option value="medium">{t.common.priority.medium}</option><option value="low">{t.common.priority.low}</option>
          </select>
        </label>
        {canEdit && !closed ? (
          <label className="flex max-w-full items-center gap-2">
            <span className="text-muted-foreground">{t.workflow.snooze}</span>
            <select className={selectClass} aria-label={t.workflow.snooze} value="" disabled={update.isPending}
              onChange={(event) => { const preset = SNOOZES[event.target.value as SnoozeKey]; if (preset) update.mutate({ snooze: preset(Date.now()) }) }}>
              <option value="">{t.workflow.choose}</option>
              {(Object.keys(SNOOZES) as SnoozeKey[]).map((key) => <option key={key} value={key}>{t.workflow.snoozes[key]}</option>)}
            </select>
          </label>
        ) : null}
        {issue.snooze_until || issue.snooze_events || issue.snooze_users ? (
          <span className="text-muted-foreground">
            {t.workflow.snoozed(issue.snooze_until ? minuteInZone(issue.snooze_until, timezone) : null, issue.snooze_events || null, issue.snooze_users || null)}
          </span>
        ) : null}
        {safeGitHubUrl(issue.github_url) ? <a className="font-medium underline" href={safeGitHubUrl(issue.github_url)!} target="_blank" rel="noreferrer noopener">{t.workflow.githubIssue}</a> : null}
        {update.isError ? <p role="alert" className="w-full text-sm text-destructive">{update.error.message}</p> : null}
      </CardContent>
    </Card>
  )
}
