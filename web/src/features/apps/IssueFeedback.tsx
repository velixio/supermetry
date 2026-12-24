import { InfoTip } from '@/components/InfoTip'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { useIssueFeedback } from './api'
import { FeedbackList } from './FeedbackList'

/** What users wrote when the app asked them what went wrong (captureFeedback or a user report). */
export function IssueFeedback({ siteId, timezone, issueId }: { siteId: number; timezone: string; issueId: number }) {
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
        <FeedbackList rows={rows} timezone={timezone} />
        {feedback.hasNextPage ? <div className="mt-3"><Button type="button" size="sm" variant="outline" disabled={feedback.isFetchingNextPage} onClick={() => void feedback.fetchNextPage()}>{t.feedback.loadOlder}</Button></div> : null}
      </CardContent>
    </Card>
  )
}
