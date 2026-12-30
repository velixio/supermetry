import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useRef, useState } from 'react'

import { Plus, Settings2 } from 'lucide-react'
import { Dialog, DialogContent, DialogHeader, DialogTitle, DialogDescription, DialogTrigger } from '@/components/ui/dialog'
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle, AlertDialogTrigger } from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import { CopyButton } from '@/features/settings/InstallRecipes'
import { privateRequest } from '@/features/settings/privateApi'
import type { components } from '@/lib/api.gen'
import { focusInstead } from '@/lib/returnFocus'
import { appsCore } from '@/messages/appsCore'
import { OtherZone } from '@/components/TimesIn'
import { fmt } from '@/lib/format'

export type DsnKey = components['schemas']['AppDSNKey']

const queryKey = (siteId: number) => ['app-dsn-keys', siteId]
const path = (siteId: number) => `/api/private/sites/${siteId}/app/dsn-keys`

/** The server builds the DSN from its public base URL; fall back to this page's origin when it has none. */
export function dsnOf(key: DsnKey, siteId: number): string {
  if (key.dsn) return key.dsn
  const url = new URL(window.location.origin)
  return `${url.protocol}//${key.public_key}@${url.host}/${siteId}`
}

export function useDsnKeys(orgId: number, siteId: number) {
  return useQuery({ queryKey: queryKey(siteId), queryFn: () => privateRequest<{ keys: DsnKey[] }>('GET', path(siteId), { orgId }) })
}

function parseOrigins(text: string): string[] {
  return text.split(/[\s,]+/).map((origin) => origin.trim()).filter(Boolean)
}

/** Inline editor for one key's allowed origins; an empty list lets any origin send. */
function EditOrigins({ orgId, siteId, dsnKey, onSaved }: { orgId: number; siteId: number; dsnKey: DsnKey; onSaved: () => unknown }) {
  const t = appsCore.dsnKeys
  const [editing, setEditing] = useState(false)
  const [text, setText] = useState('')
  const save = useMutation({
    mutationFn: () => privateRequest<DsnKey>('PATCH', `${path(siteId)}/${dsnKey.prefix}`, { orgId, body: { allowed_origins: parseOrigins(text) } }),
    onSuccess: async () => { await onSaved(); setEditing(false) },
  })
  if (!editing) {
    return (
      <div>
        <Button type="button" variant="outline" size="sm" aria-label={t.editOriginsNamed(dsnKey.prefix)} onClick={() => { setText(dsnKey.allowed_origins.join('\n')); save.reset(); setEditing(true) }}>{t.editOrigins}</Button>
      </div>
    )
  }
  return (
    <form className="flex min-w-0 flex-col gap-2" onSubmit={(event) => { event.preventDefault(); save.mutate() }}>
      <Label htmlFor={`dsn-origins-${dsnKey.prefix}`} className="sr-only">{t.originsLabelNamed(dsnKey.prefix)}</Label>
      <Textarea id={`dsn-origins-${dsnKey.prefix}`} value={text} onChange={(event) => setText(event.target.value)} placeholder="https://app.example.com" rows={3} />
      <p className="text-xs text-muted-foreground">{t.originsHelp}</p>
      {save.isError ? <p role="alert" className="text-sm text-destructive">{save.error.message}</p> : null}
      <div className="flex gap-2">
        <Button type="submit" size="sm" disabled={save.isPending}>{t.saveOrigins}</Button>
        <Button type="button" variant="outline" size="sm" onClick={() => setEditing(false)}>{t.cancel}</Button>
      </div>
    </form>
  )
}

/** DSN keys: create with optional allowed origins, revoke. The key is public by design, so it is always shown in full. */
export function DsnKeys({ orgId, siteId, timezone, keys, onCreated }: { orgId: number; siteId: number; timezone: string; keys: DsnKey[]; onCreated: (key: DsnKey) => void }) {
  const t = appsCore.dsnKeys
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [label, setLabel] = useState('')
  const [origins, setOrigins] = useState('')
  const refresh = () => client.invalidateQueries({ queryKey: queryKey(siteId) })
  const create = useMutation({
    mutationFn: () => privateRequest<DsnKey>('POST', path(siteId), { orgId, body: { label: label.trim(), allowed_origins: parseOrigins(origins) } }),
    onSuccess: async (key) => {
      client.setQueryData<{ keys: DsnKey[] }>(queryKey(siteId), (data) => ({
        keys: [key, ...(data?.keys ?? []).filter((item) => item.public_key !== key.public_key)],
      }))
      onCreated(key)
      setLabel('')
      setOrigins('')
      setOpen(false)
      await refresh()
    },
    onSettled: () => { creating.current = false },
  })
  // `isPending` is known only after the next render, so a second click without a pause would make a second key.
  const creating = useRef(false)
  const revoke = useMutation({
    mutationFn: (prefix: string) => privateRequest<void>('DELETE', `${path(siteId)}/${prefix}`, { orgId }),
    onSuccess: refresh,
  })
  // The key goes with its button, so the focus goes to the title of the section.
  const manage = useRef<HTMLButtonElement>(null)
  const box = useRef<HTMLDivElement>(null)
  const revoked = useRef(false)
  const toSection = (event: Event) => {
    const title = box.current?.querySelector('h2')
    if (title) title.tabIndex = -1
    focusInstead(event, revoked.current ? title : null)
    revoked.current = false
  }
  return (
    <div className="flex flex-wrap gap-2">
      {keys.length > 0 && (
        <Dialog>
          <DialogTrigger asChild><Button ref={manage} type="button" variant="outline" size="sm"><Settings2 />{appsCore.install.manage}</Button></DialogTrigger>
          <DialogContent className="sm:max-w-2xl" onCloseAutoFocus={(event) => {
            // Revoking the last DSN also removes the dialog trigger.
            if (!manage.current) focusInstead(event, document.getElementById('app-dsn-title'))
          }}>
            <div ref={box} className="flex min-w-0 flex-col gap-4">
              <DialogHeader>
                <DialogTitle>{t.listLabel}</DialogTitle>
                <DialogDescription>{appsCore.install.dsn.intro}</DialogDescription>
              </DialogHeader>
              {keys.some((key) => key.expires_at) ? <OtherZone timeZone={timezone} /> : null}
              <ul className="flex min-w-0 flex-col gap-3" aria-label={t.listLabel}>
                {keys.map((key) => (
                  <li key={key.public_key} className="flex min-w-0 flex-col gap-2 rounded-lg bg-card p-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="text-sm font-medium">{key.label || t.keyName(key.prefix)}</span>
                      <AlertDialog>
                        <AlertDialogTrigger asChild><Button type="button" variant="outline" size="sm" aria-label={t.revokeNamed(key.prefix)}>{t.revoke}</Button></AlertDialogTrigger>
                        <AlertDialogContent onCloseAutoFocus={toSection}>
                          <AlertDialogHeader>
                            <AlertDialogTitle>{t.revokeTitle}</AlertDialogTitle>
                            <AlertDialogDescription>{t.revokeDescription(key.prefix)}</AlertDialogDescription>
                          </AlertDialogHeader>
                          <AlertDialogFooter>
                            <AlertDialogCancel>{t.cancel}</AlertDialogCancel>
                            <AlertDialogAction onClick={() => { revoked.current = true; revoke.mutate(key.prefix) }}>{t.revokeKey}</AlertDialogAction>
                          </AlertDialogFooter>
                        </AlertDialogContent>
                      </AlertDialog>
                    </div>
                    <code className="min-w-0 break-all rounded-md bg-muted px-3 py-2 font-mono text-xs select-all" aria-label={t.dsnOfKey(key.prefix)}>{dsnOf(key, siteId)}</code>
                    <CopyButton value={dsnOf(key, siteId)} label={t.copyDsn} />
                    <p className="text-xs text-muted-foreground">
                      {key.allowed_origins.length > 0 ? t.allowedOriginsList(key.allowed_origins.join(', ')) : t.anyOrigin}
                      {key.expires_at ? <> · {t.expires(fmt.dateTime(key.expires_at, timezone))}</> : null}
                    </p>
                    <EditOrigins orgId={orgId} siteId={siteId} dsnKey={key} onSaved={refresh} />
                  </li>
                ))}
              </ul>
              {revoke.isError ? <p role="alert" className="text-sm text-destructive">{revoke.error.message}</p> : null}
            </div>
          </DialogContent>
        </Dialog>
      )}
      <Dialog open={open} onOpenChange={(next) => {
        if (creating.current) return
        if (!next) { setLabel(''); setOrigins(''); create.reset() }
        setOpen(next)
      }}>
        <DialogTrigger asChild><Button type="button" size="sm"><Plus />{t.createTitle}</Button></DialogTrigger>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{t.createTitle}</DialogTitle>
            <DialogDescription>{appsCore.install.dsn.intro}</DialogDescription>
          </DialogHeader>
          <form
            className="flex min-w-0 flex-col gap-3"
            onSubmit={(event) => { event.preventDefault(); if (creating.current) return; creating.current = true; create.mutate() }}
          >
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="dsn-label">{t.labelOptional}</Label>
              <Input id="dsn-label" value={label} maxLength={80} onChange={(event) => setLabel(event.target.value)} placeholder={t.labelPlaceholder} />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="dsn-origins">{t.originsOptional}</Label>
              <Textarea id="dsn-origins" value={origins} onChange={(event) => setOrigins(event.target.value)} placeholder="https://app.example.com" rows={2} />
              <p className="text-xs text-muted-foreground">{t.originsHelp}</p>
            </div>
            {create.isError ? <p role="alert" className="text-sm text-destructive">{create.error.message}</p> : null}
            <div><Button type="submit" disabled={create.isPending}>{t.createKey}</Button></div>
          </form>
        </DialogContent>
      </Dialog>
    </div>
  )
}

export function OtlpHelp({ apiKey }: { apiKey?: string }) {
  const t = appsCore.otlp
  return (
    <p className="text-sm text-muted-foreground">
      {t.help.beforeEndpointVariable} <code>OTEL_EXPORTER_OTLP_ENDPOINT</code> {t.help.beforeHeadersVariable} <code>OTEL_EXPORTER_OTLP_HEADERS</code> {t.help.beforeHeadersValue} <code>authorization=Bearer {apiKey ?? '<key>'}</code>{t.help.beforeSampleRate} <code>tracesSampleRate</code> {t.help.afterSampleRate}
    </p>
  )
}

/** The first key in one click, where the page would otherwise have no DSN to show. The creation dialog also takes a label and origins. */
export function CreateFirstDsn({ orgId, siteId }: { orgId: number; siteId: number }) {
  const t = appsCore.install.dsn
  const client = useQueryClient()
  // As in DsnKeys: the second of two clicks comes before the button is disabled.
  const creating = useRef(false)
  const create = useMutation({
    mutationFn: () => privateRequest<DsnKey>('POST', path(siteId), { orgId, body: { label: '', allowed_origins: [] } }),
    // The button goes when the DSN is there, so the focus goes to the title of the section.
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: queryKey(siteId) })
      const title = document.getElementById('app-dsn-title')
      if (title) { title.tabIndex = -1; title.focus() }
    },
    onError: () => { creating.current = false },
  })
  return (
    <div className="flex flex-col items-start gap-2">
      <p className="text-sm text-muted-foreground">{t.noneYet}</p>
      <Button type="button" disabled={create.isPending} onClick={() => { if (creating.current) return; creating.current = true; create.mutate() }}>{t.create}</Button>
      {create.isError ? <p role="alert" className="text-sm text-destructive">{create.error.message}</p> : null}
    </div>
  )
}
