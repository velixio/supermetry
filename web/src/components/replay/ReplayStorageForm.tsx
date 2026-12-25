import { useEffect, useState, type FormEvent } from 'react'

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { InfoTip } from '@/components/InfoTip'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Field, FieldDescription, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import type { ReplayStorageSettings } from '@/lib/replay-api'
import { pagesSiteReplay } from '@/messages/pagesSiteReplay'

import { oldStoragePlace } from './oldStoragePlace'

function EnvironmentNote({ locked }: { locked: boolean }) {
  return locked ? <FieldDescription>{pagesSiteReplay.storage.environmentLocked}</FieldDescription> : null
}

function samePlace(a: ReplayStorageSettings, b: ReplayStorageSettings) {
  if (a.backend.value !== b.backend.value) return false
  if (a.backend.value === 'disk') return a.dir.value === b.dir.value
  return (['endpoint', 'bucket', 'prefix'] as const).every((key) => a.s3.value[key] === b.s3.value[key])
}

export function ReplayStorageForm({
  settings,
  saving,
  onSave,
}: {
  settings: ReplayStorageSettings
  saving: boolean
  onSave: (settings: ReplayStorageSettings, migrate: boolean) => void
}) {
  const t = pagesSiteReplay.storage
  const [draft, setDraft] = useState(settings)
  const [confirming, setConfirming] = useState(false)
  useEffect(() => setDraft(settings), [settings])

  function submit(event: FormEvent) {
    event.preventDefault()
    if (samePlace(settings, draft)) onSave(draft, false)
    else setConfirming(true)
  }

  function save(migrate: boolean) {
    onSave(draft, migrate)
    setConfirming(false)
  }

  return (
    <>
      <form onSubmit={submit}>
        <Card>
          <CardHeader>
            <CardTitle>{t.title} <InfoTip label={t.tipLabel}>{t.tip}</InfoTip></CardTitle>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <Field data-disabled={draft.backend.locked || undefined}>
                <FieldLabel htmlFor="replay-backend">{t.backend}</FieldLabel>
                <select
                  id="replay-backend"
                  className="h-8 rounded-lg border border-input bg-transparent px-2.5 text-sm"
                  disabled={draft.backend.locked}
                  value={draft.backend.value}
                  onChange={(event) => setDraft((current) => ({ ...current, backend: { ...current.backend, value: event.target.value as 'disk' | 's3' } }))}
                >
                  <option value="disk">{t.backendDisk}</option>
                  <option value="s3">{t.backendS3}</option>
                </select>
                <EnvironmentNote locked={draft.backend.locked} />
              </Field>
              <Field data-disabled={draft.dir.locked || undefined}>
                <FieldLabel htmlFor="replay-directory">{t.directory}</FieldLabel>
                <Input id="replay-directory" disabled={draft.dir.locked} value={draft.dir.value} onChange={(event) => setDraft((current) => ({ ...current, dir: { ...current.dir, value: event.target.value } }))} />
                <EnvironmentNote locked={draft.dir.locked} />
              </Field>
              {draft.backend.value === 's3' ? (
                <FieldGroup>
                  {(['endpoint', 'bucket', 'region', 'access_key', 'prefix'] as const).map((key) => (
                    <Field data-disabled={draft.s3.locked || undefined} key={key}>
                      <FieldLabel htmlFor={`replay-s3-${key}`}>{t.s3Fields[key]}</FieldLabel>
                      <Input
                        id={`replay-s3-${key}`}
                        disabled={draft.s3.locked}
                        value={draft.s3.value[key]}
                        onChange={(event) => setDraft((current) => ({ ...current, s3: { ...current.s3, value: { ...current.s3.value, [key]: event.target.value } } }))}
                      />
                    </Field>
                  ))}
                  <FieldDescription>{draft.s3.value.secret_key_set ? t.secretSet : t.secretMissing}</FieldDescription>
                  <EnvironmentNote locked={draft.s3.locked} />
                </FieldGroup>
              ) : null}
              <Button disabled={saving} type="submit">{saving ? t.saving : t.save}</Button>
            </FieldGroup>
          </CardContent>
        </Card>
      </form>
      <AlertDialog open={confirming} onOpenChange={setConfirming}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t.migrateTitle}</AlertDialogTitle>
            <AlertDialogDescription>{t.migrateDescription}</AlertDialogDescription>
            {settings.old_storage ? <p className="break-words text-sm">{t.leaveEndsOld(oldStoragePlace(settings.old_storage))}</p> : null}
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t.cancel}</AlertDialogCancel>
            <AlertDialogAction disabled={saving} variant="outline" onClick={() => save(false)}>{t.leaveInPlace}</AlertDialogAction>
            <AlertDialogAction disabled={saving} onClick={() => save(true)}>{t.migrate}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}
