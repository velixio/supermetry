import { pagesSettingsApp } from '@/messages/pagesSettingsApp'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'

import { Button } from '@/components/ui/button'
import { FieldDescription, FieldError } from '@/components/ui/field'
import { privateRequest } from '@/features/settings/privateApi'
import type { components } from '@/lib/api.gen'
import { uiAlerts } from '@/messages/uiAlerts'

import { availableChannelIds, MissingChannels, useFormChannels } from './MissingChannels'

type Settings = components['schemas']['AppIssueWebhooks']
type Kind = Settings['kinds'][number]

// Labels are in pagesSettingsApp.webhooks.kinds, read when rendering.
const KINDS: (Kind & keyof typeof pagesSettingsApp.webhooks.kinds)[] = ['created', 'resolved', 'regressed', 'assigned', 'escalated', 'github_linked']

/** Sends issue events to existing notification channels; webhook channels are signed like alert webhooks. */
export function IssueWebhooks({ orgId, siteId, canEdit }: { orgId: number; siteId: number; canEdit: boolean }) {
  const client = useQueryClient()
  const path = `/api/private/sites/${siteId}/app/issue-webhooks`
  const settings = useQuery({ queryKey: ['app-issue-webhooks', siteId], queryFn: () => privateRequest<Settings>('GET', path, { orgId }) })
  const { channels, known, refresh } = useFormChannels(orgId)
  const refreshOnce = useRef(refresh)
  useEffect(() => refreshOnce.current(), [])
  const [chosen, setChosen] = useState<number[]>([])
  const [kinds, setKinds] = useState<Kind[]>([])
  useEffect(() => {
    if (settings.data) {
      setChosen(settings.data.channel_ids ?? [])
      setKinds(settings.data.kinds ?? [])
    }
  }, [settings.data])
  const list = channels.data?.data ?? []
  const available = availableChannelIds(chosen, list, known)
  const save = useMutation({
    mutationFn: () => privateRequest<Settings>('PUT', path, { orgId, body: { channel_ids: available, kinds } }),
    onSuccess: (value) => client.setQueryData(['app-issue-webhooks', siteId], value),
    // The server refuses a channel that was deleted since the list was loaded: load it again, so that the form names it.
    onError: refresh,
  })
  const toggle = <T,>(list: T[], value: T) => (list.includes(value) ? list.filter((v) => v !== value) : [...list, value])
  const m = pagesSettingsApp.webhooks
  return (
    <section className="flex flex-col gap-3 rounded-lg bg-card p-4" aria-label={m.title}>
      <h2 className="text-sm font-medium">{m.title}</h2>
      <FieldDescription>{m.description}</FieldDescription>
      <fieldset className="flex flex-col gap-1" disabled={!canEdit}>
        <legend className="text-sm font-medium">{m.channels}</legend>
        {list.length === 0 ? <p className="text-sm text-muted-foreground">{m.noChannels}</p> : null}
        {canEdit ? <MissingChannels count={chosen.length - available.length} /> : null}
        {list.map((channel) => (
          <label key={channel.id} className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={chosen.includes(channel.id)} onChange={() => setChosen(toggle(chosen, channel.id))} />
            {channel.name} <span className="text-muted-foreground">({uiAlerts.common.channelKind[channel.kind] ?? channel.kind})</span>
          </label>
        ))}
      </fieldset>
      <fieldset className="flex flex-col gap-1" disabled={!canEdit}>
        <legend className="text-sm font-medium">{m.events}</legend>
        {KINDS.map((kind) => (
          <label key={kind} className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={kinds.includes(kind)} onChange={() => setKinds(toggle(kinds, kind))} />
            {m.kinds[kind]}
          </label>
        ))}
      </fieldset>
      {save.error ? <FieldError>{save.error.message}</FieldError> : null}
      {save.isSuccess ? <p role="status" className="text-sm text-muted-foreground">{m.saved}</p> : null}
      {canEdit ? <div><Button type="button" disabled={save.isPending} onClick={() => save.mutate()}>{m.save}</Button></div> : null}
    </section>
  )
}
