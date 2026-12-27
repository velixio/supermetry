import { useState, type FormEvent, type ReactNode } from 'react'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import type { EarlierStorage, LeftStorageInput } from '@/lib/replay-api'
import { pagesLeftStorage } from '@/messages/pagesLeftStorage'

type S3Field = keyof typeof pagesLeftStorage.s3

/** A form in a dialog, which stays open with the reason when the server refuses. */
function FormDialog({ open, onOpenChange, title, description, action, onSubmit, children }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description: string
  action: string
  onSubmit: (values: FormData) => Promise<void>
  children: ReactNode
}) {
  const t = pagesLeftStorage
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  function change(next: boolean) {
    if (busy) return
    setError('')
    onOpenChange(next)
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy) return
    const values = new FormData(event.currentTarget)
    setBusy(true)
    setError('')
    try {
      await onSubmit(values)
      onOpenChange(false)
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : String(reason))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={change}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <form className="flex flex-col gap-4" onSubmit={(event) => void submit(event)}>
          <FieldGroup>{children}</FieldGroup>
          <FieldError>{error}</FieldError>
          <DialogFooter>
            <Button type="button" variant="outline" className="max-sm:min-h-11" disabled={busy} onClick={() => change(false)}>{t.cancel}</Button>
            <Button type="submit" className="max-sm:min-h-11" disabled={busy} aria-busy={busy}>{busy ? t.saving : action}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function S3Input({ name }: { name: S3Field }) {
  const secret = name === 'secret_key'
  return (
    <Field>
      <FieldLabel htmlFor={`left-storage-${name}`}>{pagesLeftStorage.s3[name]}</FieldLabel>
      <Input
        id={`left-storage-${name}`}
        name={name}
        required={name !== 'prefix'}
        type={secret ? 'password' : 'text'}
        autoComplete={secret ? 'new-password' : 'off'}
        autoCapitalize="off"
        spellCheck={false}
      />
    </Field>
  )
}

const text = (values: FormData, name: string) => String(values.get(name) ?? '').trim()

export function StorageKeysDialog({ open, onOpenChange, place, onSave }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  place: string
  onSave: (keys: { access_key: string; secret_key: string }) => Promise<void>
}) {
  const t = pagesLeftStorage
  return (
    <FormDialog
      open={open}
      onOpenChange={onOpenChange}
      title={t.keysTitle}
      description={t.keysDescription(place)}
      action={t.keysSave}
      onSubmit={(values) => onSave({ access_key: text(values, 'access_key'), secret_key: text(values, 'secret_key') })}
    >
      <S3Input name="access_key" />
      <S3Input name="secret_key" />
    </FormDialog>
  )
}

export function AddStorageDialog({ open, onOpenChange, earlier, onAdd }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** A storage from the audit log. Its folder is filled in; of a bucket the parts have to be entered. */
  earlier?: EarlierStorage
  onAdd: (input: LeftStorageInput) => Promise<void>
}) {
  const t = pagesLeftStorage
  const [backend, setBackend] = useState<'disk' | 's3'>(earlier?.backend ?? 'disk')
  return (
    <FormDialog
      open={open}
      onOpenChange={onOpenChange}
      title={t.addTitle}
      description={earlier?.backend === 's3' ? `${earlier.place}. ${t.addDescription}` : t.addDescription}
      action={t.addAction}
      onSubmit={(values) => onAdd(backend === 'disk'
        ? { backend, dir: text(values, 'dir') }
        : { backend, s3: {
            endpoint: text(values, 'endpoint'), bucket: text(values, 'bucket'), region: text(values, 'region'),
            prefix: text(values, 'prefix'), access_key: text(values, 'access_key'), secret_key: text(values, 'secret_key'),
          } })}
    >
      <Field>
        <FieldLabel htmlFor="left-storage-kind">{t.kind}</FieldLabel>
        <select
          id="left-storage-kind"
          className="h-8 rounded-lg border border-input bg-transparent px-2.5 text-sm max-sm:min-h-11"
          value={backend}
          onChange={(event) => setBackend(event.target.value as 'disk' | 's3')}
        >
          <option value="disk">{t.kindDisk}</option>
          <option value="s3">{t.kindS3}</option>
        </select>
      </Field>
      {backend === 'disk' ? (
        <Field>
          <FieldLabel htmlFor="left-storage-dir">{t.folder}</FieldLabel>
          <Input id="left-storage-dir" name="dir" required defaultValue={earlier?.backend === 'disk' ? earlier.place : ''} aria-describedby="left-storage-dir-hint" autoComplete="off" autoCapitalize="off" spellCheck={false} />
          <FieldDescription id="left-storage-dir-hint">{t.folderHint}</FieldDescription>
        </Field>
      ) : (
        (['endpoint', 'bucket', 'region', 'prefix', 'access_key', 'secret_key'] as const).map((name) => <S3Input key={name} name={name} />)
      )}
    </FormDialog>
  )
}
