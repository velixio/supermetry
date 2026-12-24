import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

const known = (texts: Record<string, string>, value: string): string => texts[value] ?? value

/** The words of the server in the reader's language; one that the dashboard does not know yet stays as it is. */
export const issueStatusLabel = (status: string): string => known(t.table.status, status)
export const issueKindLabel = (kind: string): string => known(t.table.kinds, kind)
export const priorityLabel = (priority: string): string => known(t.common.priority, priority)
