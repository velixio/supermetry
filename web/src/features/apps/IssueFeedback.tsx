import { InfoTip } from '@/components/InfoTip'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { useIssueFeedback } from './api'

/** What users wrote when the app asked them what went wrong (captureFeedback or a user report). */
export function IssueFeedback({ siteId, issueId }: { siteId: number; issueId: number }) {
  const feedback = useIssueFeedback(siteId, issueId)
  const rows = feedback.data?.pages.flatMap((page) => page.feedback ?? []) ?? []
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t.feedback.title} <InfoTip label={t.feedback.about}>{t.feedback.tip}</InfoTip></CardTitle>
      </CardHeader>
      <CardContent>
        {feedback.isPending ? <p role="status" className="text-sm text-muted-foreground">{t.feedback.loading}</p> : null}
        {feedback.isError ? <p role="alert" className="text-sm text-destructive">{feedback.error.message}</p> : null}
        {feedback.isSuccess && rows.length === 0 ? <p className="text-sm text-muted-foreground">{t.feedback.empty}</p> : null}
        <ul aria-label={t.feedback.title} className="flex flex-col gap-3">
          {rows.map((item) => (
            <li key={item.id} className="rounded-lg bg-card p-3 text-sm">
              <div className="mb-1 flex flex-wrap items-center gap-x-2 text-xs text-muted-foreground">
                <time dateTime={item.at} className="tabular-nums">{item.at.slice(0, 16).replace('T', ' ')}</time>
                {item.url ? <span>{t.feedback.onUrl(item.url)}</span> : null}
                {item.has_contact ? <span>{t.feedback.leftContact}</span> : null}
              </div>
              <p className="whitespace-pre-wrap break-words">{item.message}</p>
            </li>
          ))}
        </ul>
        {feedback.hasNextPage ? <div className="mt-3"><Button type="button" size="sm" variant="outline" disabled={feedback.isFetchingNextPage} onClick={() => void feedback.fetchNextPage()}>{t.feedback.loadOlder}</Button></div> : null}
      </CardContent>
    </Card>
  )
}
