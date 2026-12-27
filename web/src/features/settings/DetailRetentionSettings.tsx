import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useRef, useState } from 'react'

import type { Role } from '@/components/Sidebar'
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { retentionLabel } from '@/features/sites/SiteForm'
import { ApiProblem } from '@/lib/apiProblem'
import { useMe } from '@/lib/me'
import { isReauthRequired } from '@/lib/reauth'
import { useReauth } from '@/lib/useReauth'
import { detailRetention } from '@/messages/detailRetention'
import { pagesSettingsSite } from '@/messages/pagesSettingsSite'
import { pagesSettingsTracking } from '@/messages/pagesSettingsTracking'
import { uiFlows } from '@/messages/uiFlows'

import { DetailRemoval, detailRemovalKey, removalPoints, type RetentionSite } from './detailRemoval'
import { privateRequest } from './privateApi'

type Choice = 'totals' | 'keep'

/** Asks to sign in again. An administrator who is signed in as this person cannot do that, and needs a new session. */
export function useSettingReauth(): ReturnType<typeof useReauth> {
  const me = useMe().data
  const reauth = useReauth(undefined, { requireTotp: me?.user.totp_enabled })
  if (!me?.impersonated_by_email) return reauth
  return {
    ...reauth,
    withReauth: (run) => run().catch((error) => { throw isReauthRequired(error) ? new Error(detailRetention.newSupportSession) : error }),
  }
}

/** The server wants a confirmation, or the project is not as the person saw it: somebody has changed it since. */
export const mustConfirmRemoval = (error: unknown): boolean => error instanceof ApiProblem && error.code === 'detail_removal_confirmation_required'

/** The choice between totals only and all details after the retention period, and how far the deletion is. */
export function DetailRetentionSettings({ site, orgId, role }: { site: RetentionSite; orgId: number; role: Role }) {
  const t = detailRetention
  const client = useQueryClient()
  const { withReauth, reauthDialog } = useSettingReauth()
  const stored = site.detail_retention
  const [picked, setPicked] = useState<Choice>()
  const [asking, setAsking] = useState(false)
  // Another question is another dialog, which begins at its top: on a phone the person has scrolled down to the button.
  const [asks, setAsks] = useState(0)
  // The period that the open question names. The confirmation is for this one, also if the page has a newer one by then.
  const [seen, setSeen] = useState(site.retention_days)
  const [changed, setChanged] = useState<number>()
  const choice = picked ?? stored
  const heading = useRef<HTMLHeadingElement>(null)
  const save = useMutation({
    mutationFn: ({ detail_retention, seen_retention_days }: { detail_retention: Choice; seen_retention_days?: number }) => withReauth(() => privateRequest<RetentionSite>('PATCH', `/api/private/sites/${site.id}`, {
      orgId, body: { detail_retention, ...(detail_retention === 'totals' ? { confirm_detail_removal: true, seen_retention_days } : {}) },
    })),
    onError: async (error) => {
      if (!mustConfirmRemoval(error)) return
      let now: RetentionSite
      try {
        now = await client.fetchQuery({ queryKey: ['site', site.id], staleTime: 0, queryFn: () => privateRequest<RetentionSite>('GET', `/api/private/sites/${site.id}`, { orgId }) })
      } catch { return } // The failure of the change is shown.
      setChanged(now.retention_days)
      if (now.detail_retention === 'totals') setPicked(undefined)
      else ask(now.retention_days)
    },
    onSuccess: (value) => {
      client.setQueryData(['site', site.id], value)
      setPicked(undefined)
      setChanged(undefined)
      // The button has nothing to save now, and cannot keep the focus. The new state is below the heading.
      heading.current?.focus()
      return client.invalidateQueries({ queryKey: detailRemovalKey(site.id) })
    },
  })
  const ask = (days: number) => { setSeen(days); setAsks((count) => count + 1); setAsking(true) }
  const start = (detail_retention: Choice) => {
    setChanged(undefined)
    if (detail_retention === 'totals') ask(site.retention_days)
    else save.mutate({ detail_retention })
  }
  const allowed = role === 'owner' || role === 'admin'
  const error = save.error && !isReauthRequired(save.error) && !(changed !== undefined && mustConfirmRemoval(save.error)) ? save.error : null
  const days = site.retention_days
  if (site.is_demo) return <section aria-labelledby="detail-retention" className="flex flex-col gap-1"><h2 id="detail-retention" className="text-sm font-medium">{t.title}</h2><p className="text-sm text-muted-foreground">{t.demo}</p></section>
  const options = [
    { value: 'totals', label: t.totals, hint: t.totalsHint },
    { value: 'keep', label: t.keep, hint: t.keepHint },
  ] as const
  return (
    <section aria-labelledby="detail-retention" className="flex max-w-2xl min-w-0 flex-col gap-4">
      <div className="flex flex-col gap-1">
        <h2 ref={heading} tabIndex={-1} id="detail-retention" className="text-sm font-medium outline-none">{t.title}</h2>
        <p id="detail-retention-about" className="text-sm text-muted-foreground">{stored === undefined ? t.unknown : days ? t.days(days) : t.forever}</p>
        {allowed ? null : <p id="detail-retention-role" className="text-sm text-muted-foreground">{pagesSettingsTracking.profiles.unauthorized}</p>}
      </div>
      <RadioGroup
        aria-labelledby="detail-retention"
        aria-describedby={allowed ? 'detail-retention-about' : 'detail-retention-about detail-retention-role'}
        disabled={!allowed || save.isPending}
        value={choice ?? ''}
        onValueChange={(value) => { save.reset(); setChanged(undefined); setPicked(value as Choice) }}
      >
        {options.map(({ value, label, hint }) => (
          <div key={value} className="flex items-start gap-3">
            <RadioGroupItem id={`detail-retention-${value}`} value={value} aria-describedby={`detail-retention-${value}-hint`} className="mt-0.5" />
            <div className="flex min-w-0 flex-col gap-0.5 text-sm">
              <label htmlFor={`detail-retention-${value}`} className="font-medium max-sm:py-0.5">{label}</label>
              <span id={`detail-retention-${value}-hint`} className="text-muted-foreground">{hint}</span>
            </div>
          </div>
        ))}
      </RadioGroup>
      {error ? <p role="alert" className="text-sm text-destructive">{error.message}</p> : null}
      {changed !== undefined && !asking && !save.isPending ? <p role="alert" className="text-sm">{choice === stored ? t.periodChanged(retentionLabel(changed)) : t.changedMeanwhile(retentionLabel(changed))}</p> : null}
      {save.isSuccess && choice === stored ? <p role="status" className="text-sm text-muted-foreground">{uiFlows.site.saved}</p> : null}
      {allowed ? (
        <Button type="button" id="detail-retention-save" aria-labelledby="detail-retention-save detail-retention" className="self-start max-sm:min-h-11" disabled={save.isPending || choice === undefined || choice === stored} onClick={() => choice && start(choice)}>
          {save.isPending ? uiFlows.common.saving : pagesSettingsSite.general.save}
        </Button>
      ) : null}
      <AlertDialog open={asking} onOpenChange={setAsking}>
        <AlertDialogContent key={asks}>
          <AlertDialogHeader>
            <AlertDialogTitle>{seen ? t.confirm.title(seen) : t.confirm.titleForever}</AlertDialogTitle>
            <AlertDialogDescription asChild><PointList points={[...(changed === undefined ? [] : [t.changedMeanwhile(retentionLabel(changed))]), ...removalPoints(seen)]} /></AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{uiFlows.common.cancel}</AlertDialogCancel>
            <AlertDialogAction variant="destructive" onClick={() => { if (asking) save.mutate({ detail_retention: 'totals', seen_retention_days: seen }) }}>{t.confirm.action}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      {reauthDialog}
      <DetailRemoval site={site} orgId={orgId} />
    </section>
  )
}

export function PointList({ points, ...props }: { points: string[] } & React.ComponentProps<'ul'>) {
  return <ul {...props} className="flex list-disc flex-col gap-2 ps-5 text-start text-sm text-muted-foreground">{points.map((point) => <li key={point}>{point}</li>)}</ul>
}
