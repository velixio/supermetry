import { useState } from 'react'

import { InfoTip } from '@/components/InfoTip'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Textarea } from '@/components/ui/textarea'
import { keepFocus } from '@/lib/returnFocus'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { useCommentMutations, useIssueComments } from './api'
import { ConfirmDelete } from './ConfirmDelete'
import { minuteInZone } from './format'

const MAX_COMMENT = 10000

export function IssueComments({ siteId, timezone, issueId, canEdit }: { siteId: number; timezone: string; issueId: number; canEdit: boolean }) {
  const comments = useIssueComments(siteId, issueId)
  const { post, remove } = useCommentMutations(siteId, issueId)
  const [draft, setDraft] = useState('')
  const submit = () => post.mutate(draft.trim(), { onSuccess: () => setDraft('') })
  const error = post.error ?? remove.error
  return (
    <Card>
      <CardHeader><CardTitle>{t.comments.title} <InfoTip label={t.comments.about}>{t.comments.tip}</InfoTip></CardTitle></CardHeader>
      <CardContent className="flex flex-col gap-4">
        {comments.isError ? <p role="alert" className="text-sm text-destructive">{comments.error.message}</p> : null}
        {comments.isSuccess && comments.data.comments.length === 0 ? <p className="text-sm text-muted-foreground">{t.comments.empty}</p> : null}
        <ul className="flex flex-col gap-3">
          {(comments.data?.comments ?? []).map((comment) => (
            <li key={comment.id} className="rounded-lg bg-card p-3 text-sm">
              <div className="mb-1 flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
                <span><strong className="font-medium text-foreground">{comment.author_name || t.comments.removedUser}</strong> · {minuteInZone(comment.created_at, timezone)}{comment.edited_at ? t.comments.editedSuffix : ''}</span>
                {canEdit ? (
                  <ConfirmDelete size="sm" variant="ghost" label={t.comments.delete} name={t.comments.deleteLabel(comment.id)} title={t.comments.deleteTitle} description={t.comments.deleteDescription}
                    pending={remove.isPending} onConfirm={() => remove.mutate(comment.id, { onSuccess: () => keepFocus() })} />
                ) : null}
              </div>
              <p className="whitespace-pre-wrap break-words">{comment.body}</p>
            </li>
          ))}
        </ul>
        {error ? <p role="alert" className="text-sm text-destructive">{error.message}</p> : null}
        {canEdit ? (
          <form className="flex flex-col gap-2" onSubmit={(event) => { event.preventDefault(); if (draft.trim()) submit() }}>
            <Textarea aria-label={t.comments.add} value={draft} maxLength={MAX_COMMENT} onChange={(event) => setDraft(event.target.value)} placeholder={t.comments.placeholder} />
            <div><Button type="submit" disabled={post.isPending || draft.trim() === ''}>{t.comments.submit}</Button></div>
          </form>
        ) : null}
      </CardContent>
    </Card>
  )
}
