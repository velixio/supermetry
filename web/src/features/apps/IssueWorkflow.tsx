import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { ActionSelect } from '@/components/ActionSelect'
import { minuteInZone, safeGitHubUrl } from './format'
import { useAppAssignees, useUpdateIssue, type AppIssueDetailData } from './api'

type Priority = keyof typeof t.common.priority
const PRIORITIES: Priority[] = ['high', 'medium', 'low']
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
      <CardHeader><CardTitle className="text-base">{t.workflow.title}</CardTitle><CardDescription>{t.workflow.issueNumber(String(issue.id))}</CardDescription></CardHeader>
      <CardContent className="flex flex-wrap items-center gap-4 text-sm">
        <div className="flex max-w-full items-center gap-2">
          <span className="text-muted-foreground">{t.workflow.assignee}</span>
          <ActionSelect label={t.workflow.assignee} disabled={!canEdit} busy={update.isPending} value={String(issue.assignee_user_id ?? 0)}
            onChoose={(value) => update.mutate({ assignee: Number(value) })}
            options={[
              { value: '0', label: t.common.unassigned },
              ...(issue.assignee_user_id && !known ? [{ value: String(issue.assignee_user_id), label: issue.assignee_name || t.workflow.formerMember }] : []),
              ...members.map((m) => ({ value: String(m.user_id), label: m.name })),
            ]} />
        </div>
        <div className="flex max-w-full items-center gap-2">
          <span className="text-muted-foreground">{t.workflow.priority}</span>
          <ActionSelect label={t.workflow.priority} disabled={!canEdit} value={issue.priority}
            onChoose={(value) => update.mutate({ priority: value as Priority })}
            options={PRIORITIES.map((value) => ({ value, label: t.common.priority[value] }))} />
        </div>
        {canEdit && !closed ? (
          <div className="flex max-w-full items-center gap-2">
            <span className="text-muted-foreground">{t.workflow.snooze}</span>
            <ActionSelect label={t.workflow.snooze} value="" placeholder={t.workflow.choose} busy={update.isPending}
              onChoose={(value) => update.mutate({ snooze: SNOOZES[value as SnoozeKey](Date.now()) })}
              options={(Object.keys(SNOOZES) as SnoozeKey[]).map((key) => ({ value: key, label: t.workflow.snoozes[key] }))} />
          </div>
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
