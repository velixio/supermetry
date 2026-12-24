import { Button } from '@/components/ui/button'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { ActionSelect } from '@/components/ActionSelect'
import { useAppAssignees, useBulkIssues, type AppIssueChange, type BulkTarget } from './api'

type Priority = keyof typeof t.common.priority
const PRIORITIES: Priority[] = ['high', 'medium', 'low']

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
      <ActionSelect label={t.bulk.assignLabel} value="" placeholder={t.bulk.assignTo} busy={bulk.isPending} onChoose={(value) => run({ assignee: Number(value) })}
        options={[{ value: '0', label: t.common.unassigned }, ...(assignees.data?.members ?? []).map((member) => ({ value: String(member.user_id), label: member.name }))]} />
      <ActionSelect label={t.bulk.priorityLabel} value="" placeholder={t.bulk.priority} busy={bulk.isPending} onChoose={(value) => run({ priority: value as Priority })}
        options={PRIORITIES.map((value) => ({ value, label: t.common.priority[value] }))} />
      {bulk.isError ? <span role="alert" className="text-destructive">{bulk.error.message}</span> : null}
    </div>
  )
}
