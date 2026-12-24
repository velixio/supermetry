import { InfoTip } from '@/components/InfoTip'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { useLoadMore } from '@/lib/useLoadMore'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { useIssueFeedback } from './api'
import { FeedbackList } from './FeedbackList'

/** What users wrote when the app asked them what went wrong (captureFeedback or a user report). */
export function IssueFeedback({ siteId, timezone, issueId }: { siteId: number; timezone: string; issueId: number }) {
  const feedback = useIssueFeedback(siteId, issueId)
  const rows = feedback.data?.pages.flatMap((page) => page.feedback ?? []) ?? []
  const { list, loadMore, loadMoreError, listError } = useLoadMore<HTMLUListElement>(feedback, rows.length, JSON.stringify([siteId, issueId]))
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t.feedback.title} <InfoTip label={t.feedback.about}>{t.feedback.tip}</InfoTip></CardTitle>
      </CardHeader>
      <CardContent>
        {feedback.isPending ? <p role="status" className="text-sm text-muted-foreground">{t.feedback.loading}</p> : null}
        {listError ? <p role="alert" className="text-sm text-destructive">{listError.message}</p> : null}
        {feedback.isSuccess && rows.length === 0 ? <p className="text-sm text-muted-foreground">{t.feedback.empty}</p> : null}
        <FeedbackList ref={list} rows={rows} timezone={timezone} />
        {feedback.hasNextPage ? (
          <div className="mt-3 flex flex-col gap-2">
            {loadMoreError ? <p role="alert" className="text-sm text-destructive">{loadMoreError.message}</p> : null}
            <Button type="button" size="sm" variant="outline" className="self-start" aria-disabled={feedback.isFetchingNextPage} onClick={() => void loadMore()}>{feedback.isFetchingNextPage ? t.feedback.loading : t.feedback.loadOlder}</Button>
          </div>
        ) : null}
      </CardContent>
    </Card>
  )
}
