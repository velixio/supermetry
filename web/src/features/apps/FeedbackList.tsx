import { Link } from '@tanstack/react-router'
import type { Ref } from 'react'

import { activeLocale } from '@/lib/i18n/intl'
import { appsFeedback } from '@/messages/appsFeedback'
import { appsMoreIssues } from '@/messages/appsMoreIssues'

import type { AppFeedback } from './api'

function formatTime(iso: string, timeZone: string): string {
  const options = { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' } as const
  try {
    return new Intl.DateTimeFormat(activeLocale(), { ...options, timeZone }).format(new Date(iso))
  } catch {
    return new Intl.DateTimeFormat(activeLocale(), { ...options, timeZone: 'UTC' }).format(new Date(iso))
  }
}

/**
 * User reports of an issue or, with `project`, of the whole project, where each row also names its issue. The page
 * names the zone of the times.
 * People outside the organization write the message, page and name, so they are shown as text only. The page is
 * stored as a path without a host, so there is no address to link to.
 */
export function FeedbackList({ rows, timezone, project, ref }: {
  rows: AppFeedback[]; timezone: string; project?: { org: string; site: string }; ref?: Ref<HTMLUListElement>
}) {
  const t = appsMoreIssues.feedback
  const m = appsFeedback.item
  const [beforeUrl, afterUrl] = t.onUrl('\n').split('\n')
  return (
    <ul ref={ref} aria-label={t.title} className="flex flex-col gap-3">
      {rows.map((item) => (
        <li key={item.id} tabIndex={-1} className="min-w-0 rounded-lg bg-card p-3 text-sm outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50">
          <div className="mb-1 flex flex-wrap items-center gap-x-2 text-xs text-muted-foreground">
            <time dateTime={item.at} className="tabular-nums">{formatTime(item.at, timezone)}</time>
            {item.name ? <bdi className="wrap-anywhere font-medium text-foreground">{item.name}</bdi> : null}
            {item.url ? <span className="min-w-0 wrap-anywhere">{beforeUrl}<bdi dir="ltr">{item.url}</bdi>{afterUrl}</span> : null}
            {item.has_contact ? <span>{t.leftContact}</span> : null}
          </div>
          <p dir="auto" className="whitespace-pre-wrap wrap-anywhere">{item.message}</p>
          {project || item.release || item.environment ? (
            <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
              {project && item.issue_id ? (
                <span className="min-w-0 wrap-anywhere">
                  {m.issue}{' '}
                  <Link className="font-medium text-foreground underline underline-offset-2" to="/app/$org/$site/issues/$issue" params={{ ...project, issue: String(item.issue_id) }}>
                    <bdi>{item.issue_title || `#${item.issue_id}`}</bdi>
                  </Link>
                </span>
              ) : project ? <span>{m.noIssue}</span> : null}
              {item.release ? <span className="wrap-anywhere">{m.release} <bdi>{item.release}</bdi></span> : null}
              {item.environment ? <span className="wrap-anywhere">{m.environment} <bdi>{item.environment}</bdi></span> : null}
            </div>
          ) : null}
        </li>
      ))}
    </ul>
  )
}
