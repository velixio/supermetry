import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useRef, useState } from 'react'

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
export function DsnKeys({ orgId, siteId, timezone, keys }: { orgId: number; siteId: number; timezone: string; keys: DsnKey[] }) {
  const t = appsCore.dsnKeys
  const client = useQueryClient()
  const [label, setLabel] = useState('')
  const [origins, setOrigins] = useState('')
  const refresh = () => client.invalidateQueries({ queryKey: queryKey(siteId) })
  const create = useMutation({
    mutationFn: () => privateRequest<DsnKey>('POST', path(siteId), { orgId, body: { label: label.trim(), allowed_origins: parseOrigins(origins) } }),
    onSuccess: () => { setLabel(''); setOrigins(''); return refresh() },
    onSettled: () => { creating.current = false },
  })
  // `isPending` is known only after the next render, so a second click without a pause would make a second key.
  const creating = useRef(false)
  const revoke = useMutation({
    mutationFn: (prefix: string) => privateRequest<void>('DELETE', `${path(siteId)}/${prefix}`, { orgId }),
    onSuccess: refresh,
  })
  // The key goes with its button, so the focus goes to the title of the section.
  const box = useRef<HTMLDivElement>(null)
  const revoked = useRef(false)
  const toSection = (event: Event) => {
    const title = box.current?.closest('section')?.querySelector('h2')
    if (title) title.tabIndex = -1
    focusInstead(event, revoked.current ? title : null)
    revoked.current = false
  }
  return (
    <div ref={box} className="flex min-w-0 flex-col gap-4">
      {keys.some((key) => key.expires_at) ? <OtherZone timeZone={timezone} /> : null}
      {keys.length > 0 ? (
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
              <p className="text-xs text-muted-foreground">
                {key.allowed_origins.length > 0 ? t.allowedOriginsList(key.allowed_origins.join(', ')) : t.anyOrigin}
                {key.expires_at ? <> · {t.expires(fmt.dateTime(key.expires_at, timezone))}</> : null}
              </p>
              <EditOrigins orgId={orgId} siteId={siteId} dsnKey={key} onSaved={refresh} />
            </li>
          ))}
        </ul>
      ) : null}
      {revoke.isError ? <p role="alert" className="text-sm text-destructive">{revoke.error.message}</p> : null}
      <form
        className="flex min-w-0 flex-col gap-3 rounded-lg bg-muted/30 p-3"
        onSubmit={(event) => { event.preventDefault(); if (creating.current) return; creating.current = true; create.mutate() }}
      >
        <h3 className="text-sm font-medium">{t.createTitle}</h3>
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
    </div>
  )
}

/** OpenTelemetry endpoint and key beside the DSN. The key is the DSN public key (it can only send), so it is shown in full. */
export function OtlpSetup({ endpoint, apiKey }: { endpoint: string; apiKey: string | undefined }) {
  const t = appsCore.otlp
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <div className="flex min-w-0 flex-col gap-2">
        <span className="text-sm font-medium">{t.endpoint}</span>
        <code className="min-w-0 break-all rounded-md bg-muted px-3 py-2 font-mono text-sm select-all" aria-label={t.endpoint}>{endpoint}</code>
        <CopyButton value={endpoint} label={t.copyUrl} />
      </div>
      <div className="flex min-w-0 flex-col gap-2">
        <span className="text-sm font-medium">{t.key}</span>
        {apiKey
          ? <><code className="min-w-0 break-all rounded-md bg-muted px-3 py-2 font-mono text-sm select-all" aria-label={t.key}>{apiKey}</code><CopyButton value={apiKey} label={t.copyKey} /></>
          : <p className="text-sm text-muted-foreground">{t.noKey}</p>}
      </div>
      <p className="text-sm text-muted-foreground">
        {t.help.beforeEndpointVariable} <code>OTEL_EXPORTER_OTLP_ENDPOINT</code> {t.help.beforeHeadersVariable} <code>OTEL_EXPORTER_OTLP_HEADERS</code> {t.help.beforeHeadersValue} <code>authorization=Bearer {apiKey ?? '<key>'}</code>{t.help.beforeSampleRate} <code>tracesSampleRate</code> {t.help.afterSampleRate}
      </p>
    </div>
  )
}

/** The first key in one click, where the page would otherwise have no DSN to show. The form below also takes a label and origins. */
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

export function PrimaryDsn({ dsn }: { dsn: string }) {
  const t = appsCore.dsnKeys
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <code className="min-w-0 break-all rounded-md bg-muted px-3 py-2 font-mono text-sm select-all" aria-label={t.dsn}>{dsn}</code>
      <CopyButton value={dsn} label={t.copyDsn} />
    </div>
  )
}
