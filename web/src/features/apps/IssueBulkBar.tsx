import { Button } from '@/components/ui/button'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { useAppAssignees, useBulkIssues, type AppIssueChange, type BulkTarget } from './api'

const selectClass = 'h-9 rounded-lg border border-input bg-background px-2 text-sm disabled:opacity-50'

/** Actions on the checked issues, or on every issue the current search matches. */
export function IssueBulkBar({ siteId, count, matching, target, onDone }: {
  siteId: number
  /** How many issues the action will cover, for the label. */
  count: number
  /** Whether the action covers everything the search matches rather than the checked rows. */
  matching: boolean
  target: BulkTarget
  /** Called with a summary such as "Updated 3, skipped 1." once the change went through. */
  onDone: (summary: string) => void
}) {
  const bulk = useBulkIssues(siteId)
  const assignees = useAppAssignees(siteId)
  const run = (change: AppIssueChange) => {
    bulk.mutate({ target, change }, {
      onSuccess: (result) => {
        onDone(result.skipped.length > 0 ? t.bulk.updatedSkipped(result.updated.length, result.skipped.length) : t.bulk.updated(result.updated.length))
      },
    })
  }
  return (
    <div role="toolbar" aria-label={t.bulk.toolbar} className="flex flex-wrap items-center gap-2 rounded-lg bg-muted/40 p-2 text-sm">
      <span className="font-medium">{matching ? t.bulk.allMatching(count) : t.bulk.selected(count)}</span>
      <Button size="sm" variant="outline" disabled={bulk.isPending} onClick={() => run({ status: 'resolved' })}>{t.bulk.resolve}</Button>
      <Button size="sm" variant="outline" disabled={bulk.isPending} onClick={() => run({ status: 'ignored' })}>{t.bulk.ignore}</Button>
      <Button size="sm" variant="outline" disabled={bulk.isPending} onClick={() => run({ archive: true })}>{t.bulk.archive}</Button>
      <select className={selectClass} aria-label={t.bulk.assignLabel} value="" disabled={bulk.isPending}
        onChange={(event) => { if (event.target.value !== '') run({ assignee: Number(event.target.value) }) }}>
        <option value="">{t.bulk.assignTo}</option>
        <option value={0}>{t.common.unassigned}</option>
        {(assignees.data?.members ?? []).map((member) => <option key={member.user_id} value={member.user_id}>{member.name}</option>)}
      </select>
      <select className={selectClass} aria-label={t.bulk.priorityLabel} value="" disabled={bulk.isPending}
        onChange={(event) => { if (event.target.value !== '') run({ priority: event.target.value as 'high' | 'medium' | 'low' }) }}>
        <option value="">{t.bulk.priority}</option>
        <option value="high">{t.common.priority.high}</option><option value="medium">{t.common.priority.medium}</option><option value="low">{t.common.priority.low}</option>
      </select>
      {bulk.isError ? <span role="alert" className="text-destructive">{bulk.error.message}</span> : null}
    </div>
  )
}
