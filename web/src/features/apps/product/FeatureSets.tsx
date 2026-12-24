import { useState } from 'react'

import { InfoTip } from '@/components/InfoTip'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { appsMoreProduct as t } from '@/messages/appsMoreProduct'

import type { AppSearch } from '../search'
import { formatShare, parseFeatureNames, useCreateFeatureSet, useDeleteFeatureSet, useFeatureAdoption, useFeatureSets, type AppFeatureSetData } from './api'

function FeatureRow({ siteId, feature, search, timezone, canEdit }: { siteId: number; feature: AppFeatureSetData; search: AppSearch; timezone: string; canEdit: boolean }) {
  const adoption = useFeatureAdoption(siteId, feature.id, search, timezone)
  const remove = useDeleteFeatureSet(siteId)
  return (
    <li className="flex flex-wrap items-center justify-between gap-3 rounded-lg bg-card p-3">
      <div className="min-w-0">
        <p className="font-medium">{feature.name}</p>
        <p className="truncate text-xs text-muted-foreground">{feature.event_names.join(', ')}</p>
      </div>
      <div className="flex items-center gap-3">
        {adoption.isError ? <p role="alert" className="text-sm text-destructive">{adoption.error.message}</p> : <span className="text-sm tabular-nums" aria-label={t.features.adoptionOf(feature.name)}>
          {adoption.data ? t.features.adoption(formatShare(adoption.data.share), adoption.data.users, adoption.data.active_users) : '…'}
        </span>}
        {canEdit ? <Button type="button" size="sm" variant="outline" disabled={remove.isPending} onClick={() => remove.mutate(feature.id)}>{t.features.delete(feature.name)}</Button> : null}
      </div>
    </li>
  )
}

export function FeatureSets({ siteId, search, timezone, canEdit }: { siteId: number; search: AppSearch; timezone: string; canEdit: boolean }) {
  const features = useFeatureSets(siteId)
  const create = useCreateFeatureSet(siteId)
  const [name, setName] = useState('')
  const [names, setNames] = useState('')
  const [error, setError] = useState<string | null>(null)

  function submit(event: React.FormEvent) {
    event.preventDefault()
    const trimmed = name.trim()
    const parsed = parseFeatureNames(names)
    const problem = trimmed === '' ? t.features.enterName : trimmed.length > 80 ? t.features.nameTooLong : parsed.error
    setError(problem)
    if (problem) return
    create.mutate({ name: trimmed, event_names: parsed.names }, {
      onSuccess: () => { setName(''); setNames('') },
      onError: (failure) => setError(failure.message),
    })
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t.features.title} <InfoTip label={t.features.about}>{t.features.tip}</InfoTip></CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {features.isError ? <p role="alert" className="text-sm text-destructive">{features.error.message}</p> : null}
        {features.data && features.data.features.length === 0 ? <p className="text-sm text-muted-foreground">{t.features.empty}</p> : null}
        <ul className="flex flex-col gap-2">
          {(features.data?.features ?? []).map((feature) => <FeatureRow key={feature.id} siteId={siteId} feature={feature} search={search} timezone={timezone} canEdit={canEdit} />)}
        </ul>
        {canEdit ? (
          <form className="flex flex-col gap-3" onSubmit={submit} noValidate>
            <Field>
              <FieldLabel htmlFor="feature-name">{t.features.name}</FieldLabel>
              <Input id="feature-name" value={name} maxLength={80} onChange={(event) => setName(event.target.value)} />
            </Field>
            <Field>
              <FieldLabel htmlFor="feature-events">{t.features.events}</FieldLabel>
              <Textarea id="feature-events" value={names} rows={3} onChange={(event) => setNames(event.target.value)} />
              <FieldDescription>{t.features.eventsNote}</FieldDescription>
            </Field>
            {error ? <p role="alert" className="text-sm text-destructive">{error}</p> : null}
            <div><Button type="submit" className="h-auto min-h-9 max-w-full whitespace-normal" disabled={create.isPending}>{t.features.create}</Button></div>
          </form>
        ) : null}
      </CardContent>
    </Card>
  )
}
