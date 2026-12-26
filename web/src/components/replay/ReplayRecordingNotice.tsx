import { InfoIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import type { SiteSettings } from '@/lib/replay-api'
import { pagesSiteReplay } from '@/messages/pagesSiteReplay'

import { replayOffReason } from './off-reason'

// Recording permission is independent of authorization to read retained replays.
export function ReplayRecordingNotice({ settings, pending, error, onRetry, org, site }: {
  settings?: SiteSettings
  pending: boolean
  error?: Error | null
  onRetry: () => void
  org: string
  site: string
}) {
  if (!pending && !error && settings?.enabled) return null
  const t = pagesSiteReplay.notice
  const states = pagesSiteReplay.state

  const strip = 'flex min-h-9 items-center gap-2 rounded-md bg-muted/50 px-3 text-sm max-sm:flex-wrap max-sm:py-2'
  const settingsLink = <a className="font-medium underline sm:shrink-0 underline-offset-4" href={`/app/${encodeURIComponent(org)}/${encodeURIComponent(site)}/settings/replay`}>{t.settingsLink}</a>

  if (pending) return <aside className={strip} aria-label={t.label}><p role="status" className="min-w-0 flex-1">{t.loading}</p>{settingsLink}</aside>
  if (error) return <aside className={strip} aria-label={t.label}>
    <div role="alert" className="flex min-w-0 flex-1 items-center gap-2 max-sm:basis-full max-sm:flex-wrap">
      <p className="font-medium wrap-anywhere sm:shrink-0">{t.loadFailed}</p>
      <p className="min-w-0 text-muted-foreground max-sm:basis-full max-sm:wrap-anywhere sm:truncate" title={error.message}>{error.message}</p>
      <Button className="ms-auto h-7 max-sm:h-auto max-sm:min-h-7 max-sm:max-w-full max-sm:whitespace-normal max-sm:wrap-anywhere" variant="secondary" size="sm" onClick={onRetry}>{t.retry}</Button>
    </div>
    {settingsLink}
  </aside>
  if (!settings) return <aside className={strip} aria-label={t.label}><p role="status" className="min-w-0 flex-1 truncate">{t.unavailable}</p>{settingsLink}</aside>

  const instanceOff = settings.restrictions?.includes('instance_replay_disabled') || settings.instance_enabled === false
  const projectOff = settings.restrictions?.includes('project_replay_disabled') || settings.configured_enabled === false
  const offReason = replayOffReason(settings)
  const instanceText = t.instanceOff
  const projectText = t.projectOff
  // The strip shows only the most relevant sentence; the rest stays in the DOM for assistive tech.
  const primary = instanceOff ? instanceText : projectOff ? projectText : offReason ? offReason : settings.enabled ? t.recordingFollowsSettings : ''
  const extra = instanceOff && projectOff ? projectText : ''
  const stateOf = (value?: boolean) => value === undefined ? states.unavailable : value ? states.on : states.off
  const permission = t.permission(stateOf(settings.instance_enabled), stateOf(settings.configured_enabled))

  return <aside className={strip} aria-label={t.label}>
    <InfoIcon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
    <h2 className="font-medium sm:shrink-0">{settings.enabled ? t.recordingOn : t.recordingOff}</h2>
    {primary ? <p className="min-w-0 flex-1 wrap-anywhere text-muted-foreground max-sm:basis-full" title={[primary, extra, permission].filter(Boolean).join(' ')}>{primary}</p> : <span className="flex-1" />}
    <div className="sr-only">
      <p>{permission}</p>
      {extra ? <p>{extra}</p> : null}
      <p>{t.existingRemain}</p>
    </div>
    {settingsLink}
  </aside>
}
