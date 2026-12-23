import { Link } from '@tanstack/react-router'
import { useEffect, useRef, useState } from 'react'

import { ErrorState } from '@/components/ErrorState'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { isQueryTimeout } from '@/lib/apiProblem'
import { appsFeedback as t } from '@/messages/appsFeedback'
import { appsMoreIssues } from '@/messages/appsMoreIssues'

import { useProjectFeedback } from './api'
import { FeedbackList } from './FeedbackList'
import { FEEDBACK_FILTERS, type FeedbackFilter } from './search'
import { feedbackSnippets } from './sdkSnippets'

/** All user feedback of a project, newest first, also the reports that belong to no issue. */
export function FeedbackPage({ org, site, siteId, timezone, filter, onFilter }: {
  org: string; site: string; siteId: number; timezone: string; filter: FeedbackFilter; onFilter: (next: FeedbackFilter) => void
}) {
  const feedback = useProjectFeedback(siteId, filter)
  const loadError = isQueryTimeout(feedback.error) ? feedback.error?.message : t.loadFailed
  const rows = feedback.data?.pages.flatMap((page) => page.feedback) ?? []
  // A filter that finds nothing may hide that the project has no feedback at all: then the page says how to send some.
  // By the data, not by isSuccess: a failed refresh in the background keeps the last answer.
  const empty = feedback.data !== undefined && rows.length === 0
  const filteredEmpty = filter !== 'all' && empty
  const all = useProjectFeedback(siteId, 'all', filteredEmpty)
  const none = filter === 'all' ? empty : filteredEmpty && all.data?.pages[0]?.feedback.length === 0
  const loading = feedback.isPending || (filteredEmpty && all.isPending)
  // Screen readers hear the result of a filter change, but not of the first load: then they read the page anyway.
  const [last, setLast] = useState({ filter, changed: false })
  if (last.filter !== filter) setLast({ filter, changed: true })
  const first = feedback.data?.pages[0]
  let result = ''
  if (last.changed && none) result = t.empty.title
  else if (last.changed && first) result = (first.more ? t.result.newest : t.result.count)(t.filter[filter], first.feedback.length)
  const list = useRef<HTMLUListElement>(null)
  // Takes the focus from buttons that disappear when they are used.
  const filterButton = useRef<HTMLButtonElement>(null)
  // Index of the first row of a page being loaded: it takes the focus, as the button may be gone by then.
  const firstNew = useRef<number | null>(null)
  useEffect(() => {
    if (firstNew.current === null || feedback.isFetchingNextPage) return
    // Without new rows the button is gone too, unless loading failed: the last row takes the focus.
    const row = list.current?.children[Math.min(firstNew.current, rows.length - 1)] as HTMLElement | undefined
    if (!feedback.isError) row?.focus()
    firstNew.current = null
  }, [feedback.data, rows.length, feedback.isFetchingNextPage, feedback.isError])
  const loadOlder = () => {
    if (feedback.isFetchingNextPage) return
    firstNew.current = rows.length
    void feedback.fetchNextPage()
  }
  return (
    <PageContainer width="narrow">
      <PageHeader
        title={t.title}
        description={t.description}
        actions={(
          <Select value={filter} onValueChange={(value) => { firstNew.current = null; onFilter(value as FeedbackFilter) }}>
            <SelectTrigger ref={filterButton} aria-label={t.filter.label}><SelectValue /></SelectTrigger>
            <SelectContent>{FEEDBACK_FILTERS.map((value) => <SelectItem key={value} value={value}>{t.filter[value]}</SelectItem>)}</SelectContent>
          </Select>
        )}
      />
      {/* Always in the page, so that a change of its text is announced. */}
      <p role="status" className={loading ? 'text-sm text-muted-foreground' : 'sr-only'}>{loading ? appsMoreIssues.feedback.loading : result}</p>
      {feedback.isError && !feedback.data ? <ErrorState level="page" detail={loadError} onRetry={() => { filterButton.current?.focus(); void feedback.refetch() }} /> : null}
      {none ? <FeedbackSetup org={org} site={site} /> : null}
      {filteredEmpty && !none && !loading ? (
        <div className="flex flex-col items-start gap-3 rounded-lg bg-card p-4">
          <p className="text-sm text-muted-foreground">{t.filteredEmpty[filter]}</p>
          <Button type="button" size="sm" variant="outline" onClick={() => { filterButton.current?.focus(); onFilter('all') }}>{t.filteredEmpty.showAll}</Button>
        </div>
      ) : null}
      {rows.length > 0 ? <p className="text-sm text-muted-foreground">{t.privacy}</p> : null}
      {rows.length > 0 ? <FeedbackList ref={list} rows={rows} timezone={timezone} project={{ org, site }} /> : null}
      {feedback.isError && feedback.data ? <p role="alert" className="text-sm text-destructive">{loadError}</p> : null}
      {feedback.hasNextPage ? (
        <div><Button type="button" size="sm" variant="outline" aria-disabled={feedback.isFetchingNextPage} onClick={loadOlder}>{feedback.isFetchingNextPage ? appsMoreIssues.feedback.loading : appsMoreIssues.feedback.loadOlder}</Button></div>
      ) : null}
    </PageContainer>
  )
}

/** Shown while a project has no feedback at all: how to send some. */
function FeedbackSetup({ org, site }: { org: string; site: string }) {
  const m = t.empty
  const steps = [
    { key: 'widget', title: m.widgetTitle, text: m.widget, code: feedbackSnippets.widget },
    { key: 'own', title: m.ownTitle, text: m.own, code: feedbackSnippets.own },
  ]
  return (
    <section aria-labelledby="feedback-empty-title" className="flex min-w-0 flex-col gap-4 rounded-lg bg-card p-4">
      <div className="flex flex-col gap-1">
        <h2 id="feedback-empty-title" className="text-sm font-medium">{m.title}</h2>
        <p className="text-sm text-muted-foreground">
          {m.intro}{' '}
          <Link className="font-medium text-foreground underline underline-offset-2" to="/app/$org/$site/settings/installation" params={{ org, site }}>{m.setUp}</Link>
        </p>
      </div>
      {steps.map((step) => (
        <div key={step.key} className="flex min-w-0 flex-col gap-2">
          <h3 id={`feedback-${step.key}`} className="text-sm font-medium">{step.title}</h3>
          <p className="text-sm text-muted-foreground">{step.text}</p>
          <pre role="group" aria-label={`${step.title}: ${m.codeLabel}`} dir="ltr" tabIndex={0} className="overflow-auto rounded-lg bg-muted p-3 text-xs"><code>{step.code}</code></pre>
        </div>
      ))}
      <p className="text-sm text-muted-foreground">{m.dialogBefore} <code>{feedbackSnippets.unsupportedDialog}</code>{m.dialogAfter}</p>
    </section>
  )
}
