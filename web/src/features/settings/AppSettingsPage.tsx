import { appsCore } from '@/messages/appsCore'
import { pagesSiteSites } from '@/messages/pagesSiteSites'
import { uiFlows } from '@/messages/uiFlows'
import { pagesSettingsApp } from '@/messages/pagesSettingsApp'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useLayoutEffect, useRef, useState, type FormEvent } from 'react'
import { flushSync } from 'react-dom'

import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription,
  AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { PageHeader } from '@/components/PageHeader'
import { OtherZone } from '@/components/TimesIn'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { AppRulesSection } from '@/features/settings/AppRulesSection'
import { privateRequest } from '@/features/settings/privateApi'
import { IssueWebhooks } from '@/features/settings/IssueWebhooks'
import type { components } from '@/lib/api.gen'
import { fmt } from '@/lib/format'
import { focusInstead } from '@/lib/returnFocus'
import { AppKeyDialog, PublicIngestKey } from '@/features/sites/AppKeyDialog'
import { rotateAppIngestKey } from '@/features/sites/api'
import { ui } from '@/messages/ui'

/** As maxAppUserIDBytes of the server. */
const maxUserIdBytes = 512

type Omissions = NonNullable<components['schemas']['AppSettings']['sentry_omissions']>

function SentryOmissions({ counts }: { counts: Omissions }) {
  const messages = pagesSettingsApp.omissions
  const reasons = (Object.keys(messages.reasons) as (keyof Omissions)[]).filter((key) => (counts[key] ?? 0) > 0)
  if (!reasons.length) return null
  return (
    <section className="flex flex-col gap-3 rounded-lg bg-card p-4" aria-labelledby="sentry-omissions">
      <h2 className="font-medium" id="sentry-omissions">{messages.title}</h2>
      <p className="text-sm text-muted-foreground">{messages.help}</p>
      <dl className="flex flex-col gap-2 text-sm">
        {reasons.map((key) => (
          <div key={key} className="flex flex-wrap justify-between gap-2">
            <dt className="min-w-0 flex-1 basis-56 break-words">{messages.reasons[key]}</dt>
            <dd className="font-medium tabular-nums">{fmt.number(counts[key]!)}</dd>
          </div>
        ))}
      </dl>
    </section>
  )
}

type AppSettings = {
  sentry_omissions?: Omissions
  tag_allowlist: string[]
  max_report_age_days: number
  environments: string[]
  filter_extensions: boolean | null
  filter_crawlers: boolean | null
  filter_localhost: boolean | null
  electron_symbols?: boolean | null
  performance_enabled?: boolean | null
  span_retention_days?: number
  log_retention_days?: number
  log_daily_quota?: number | null
  metric_daily_quota?: number | null
  filter_localhost_default: boolean
}
// An install's erasure has no counts. The answer names the URL of its status: as
// the only one, or next to that of the user's.
type Erasure = {
  id: number
  status: 'pending' | 'running' | 'settling' | 'done' | 'failed'
  status_url?: string
  install_status_url?: string
  bodies_deleted: number
  events_anonymized: number
  last_error: string | null
}
const ERASURE_POLL_MS = 2000
type IngestKey = components['schemas']['AppIngestKeyList']['keys'][number]

const toList = (text: string) => [...new Set(text.split(/[,\n]/).map((item) => item.trim()).filter(Boolean))]

export function AppSettingsPage({ orgId, siteId, publicId, timezone, role }: { orgId: number; siteId: number; publicId: string; timezone: string; role?: string }) {
  const client = useQueryClient()
  const base = `/api/private/sites/${siteId}`
  const settings = useQuery({ queryKey: ['app-settings', siteId], queryFn: () => privateRequest<AppSettings>('GET', `${base}/app-settings`, { orgId }) })
  const keys = useQuery({ queryKey: ['app-ingest-keys', siteId], queryFn: () => privateRequest<{ keys: IngestKey[] }>('GET', `${base}/ingest-keys`, { orgId }) })
  const [tags, setTags] = useState('')
  const [age, setAge] = useState('7')
  const [environments, setEnvironments] = useState('')
  const [confirming, setConfirming] = useState(false)
  // Each step of rotating the key replaces or disables the button just used, so the focus moves to the note and back.
  const rotateNote = useRef<HTMLParagraphElement>(null)
  const rotateButton = useRef<HTMLButtonElement>(null)
  const wasConfirming = useRef(false)
  useLayoutEffect(() => {
    if (wasConfirming.current === confirming) return
    wasConfirming.current = confirming
    ;(confirming ? rotateNote : rotateButton).current?.focus()
  }, [confirming])
  const [issued, setIssued] = useState('')
  const [extensions, setExtensions] = useState(true)
  const [crawlers, setCrawlers] = useState(true)
  const [localhost, setLocalhost] = useState(false)
  const [electronSymbols, setElectronSymbols] = useState(true)
  const [logDays, setLogDays] = useState('7')
  const [logQuota, setLogQuota] = useState('5000000')
  const [metricQuota, setMetricQuota] = useState('50000000')
  // Until the owner flips the localhost switch the project keeps following the server default.
  const [localhostTouched, setLocalhostTouched] = useState(false)
  const [eraseId, setEraseId] = useState('')
  const [eraseInstall, setEraseInstall] = useState('')
  const eraseBytes = new TextEncoder().encode(eraseId.trim()).length
  const eraseTooLong = eraseBytes > maxUserIdBytes
  const [erasing, setErasing] = useState(false)
  // The button stays disabled while the server erases, so the focus goes to the title of its section.
  const eraseTitle = useRef<HTMLHeadingElement>(null)
  const eraseSent = useRef(false)
  const [erasureOf, setErasureOf] = useState<{ user?: string; install?: string } | null>(null)
  const canErase = role === 'owner' || role === 'admin'

  function show(value: AppSettings) {
    setTags(value.tag_allowlist.join('\n'))
    setAge(String(value.max_report_age_days))
    setEnvironments(value.environments.join('\n'))
    setExtensions(value.filter_extensions !== false)
    setCrawlers(value.filter_crawlers !== false)
    setLocalhost(value.filter_localhost ?? value.filter_localhost_default)
    setElectronSymbols(value.electron_symbols !== false)
    setLogDays(String(value.log_retention_days || 7))
    setLogQuota(String(value.log_daily_quota ?? 5_000_000))
    setMetricQuota(String(value.metric_daily_quota ?? 50_000_000))
    setLocalhostTouched(value.filter_localhost !== null && value.filter_localhost !== undefined)
  }
  useEffect(() => { if (settings.data) show(settings.data) }, [settings.data])

  const save = useMutation({
    mutationFn: () => privateRequest<AppSettings>('PUT', `${base}/app-settings`, {
      orgId,
      body: {
        tag_allowlist: toList(tags), max_report_age_days: Number(age), environments: toList(environments),
        filter_extensions: extensions, filter_crawlers: crawlers, filter_localhost: localhostTouched ? localhost : null, electron_symbols: electronSymbols,
        // The server resets any field left out, so send back what this form does not edit.
        performance_enabled: settings.data?.performance_enabled ?? null, span_retention_days: settings.data?.span_retention_days ?? 0,
        log_retention_days: Number(logDays), log_daily_quota: Number(logQuota), metric_daily_quota: Number(metricQuota),
      },
    }),
    onSuccess: (value) => { show(value); client.setQueryData(['app-settings', siteId], { sentry_omissions: settings.data?.sentry_omissions, ...value }) },
  })
  const rotate = useMutation({
    mutationFn: () => rotateAppIngestKey(siteId, orgId),
    onSuccess: (result) => {
      // The button is back, with the focus, before the dialog opens: the dialog then returns to it.
      flushSync(() => setConfirming(false))
      setIssued(result.key)
      void client.invalidateQueries({ queryKey: ['app-ingest-keys', siteId] })
    },
  })

  const eraseUser = eraseId.trim()
  const install = eraseInstall.trim()
  const erase = useMutation({
    mutationFn: () => privateRequest<Erasure>('POST', `${base}/app/users/erase`, { orgId, body: { ...(eraseUser ? { user_id: eraseUser } : {}), ...(install ? { install_id: install } : {}) } }),
    onSuccess: (value) => {
      const user = eraseUser ? `${base}/app/users/erasures/${value.id}` : undefined
      client.setQueryData(['app-erasure', user ?? value.status_url], value)
      setErasureOf({ user, install: user ? value.install_status_url : value.status_url })
    },
    onSettled: () => setErasing(false),
  })
  // The server erases in the background; poll until each request settles.
  const poll = (path: string | undefined) => ({
    queryKey: ['app-erasure', path],
    enabled: path !== undefined,
    queryFn: () => privateRequest<Erasure>('GET', path!, { orgId }),
    refetchInterval: (query: { state: { data?: Erasure } }) => {
      const status = query.state.data?.status
      return status === 'done' || status === 'failed' ? false : ERASURE_POLL_MS
    },
  })
  const userErasure = useQuery(poll(erasureOf?.user))
  const installErasure = useQuery(poll(erasureOf?.install))
  const asked = [erasureOf?.user ? userErasure : null, erasureOf?.install ? installErasure : null].filter((query) => query !== null)
  const user = erasureOf?.user ? userErasure.data : undefined
  const failed = asked.find((query) => query.data?.status === 'failed')?.data
  const pollError = asked.find((query) => query.error)?.error
  const erased = asked.length > 0 && asked.every((query) => query.data?.status === 'done')
  const underWay = asked.some((query) => query.data?.status !== 'done' && query.data?.status !== 'failed')
  const working = erase.isPending || underWay

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    save.mutate()
  }

  const m = pagesSettingsApp
  const date = (value: string) => fmt.dateTime(value, timezone)
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={ui.sidebar.subPages.app} />
      {settings.data?.sentry_omissions && <SentryOmissions counts={settings.data.sentry_omissions} />}
      <form className="flex flex-col gap-4 rounded-lg bg-card p-4" onSubmit={submit}>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="app-tags">{m.settings.tagAllowlist}</FieldLabel>
            <Textarea id="app-tags" value={tags} onChange={(event) => setTags(event.target.value)} />
            <FieldDescription>{m.settings.tagAllowlistHelp}</FieldDescription>
          </Field>
          <Field>
            <FieldLabel htmlFor="app-age">{m.settings.maxReportAge}</FieldLabel>
            <Input id="app-age" type="number" min={1} max={30} value={age} onChange={(event) => setAge(event.target.value)} />
          </Field>
          <Field>
            <FieldLabel htmlFor="app-environments">{m.settings.environments}</FieldLabel>
            <Textarea id="app-environments" value={environments} onChange={(event) => setEnvironments(event.target.value)} />
            <FieldDescription>{m.settings.environmentsHelp}</FieldDescription>
          </Field>
          <Field>
            <FieldLabel>{m.settings.inboundFilters}</FieldLabel>
            <FieldDescription>{m.settings.inboundFiltersHelp}</FieldDescription>
            <FilterSwitch id="filter-extensions" label={m.settings.filterExtensions} checked={extensions} onChange={setExtensions}
              hint={m.settings.filterExtensionsHint} />
            <FilterSwitch id="filter-crawlers" label={m.settings.filterCrawlers} checked={crawlers} onChange={setCrawlers}
              hint={m.settings.filterCrawlersHint} />
            <FilterSwitch id="filter-localhost" label={m.settings.filterLocalhost} checked={localhost}
              onChange={(value) => { setLocalhost(value); setLocalhostTouched(true) }}
              hint={settings.data?.filter_localhost_default ? m.settings.filterLocalhostHintDefaultOn : m.settings.filterLocalhostHintDefaultOff} />
          </Field>
          <Field>
            <FieldLabel>{m.settings.nativeCrashes}</FieldLabel>
            <FilterSwitch id="electron-symbols" label={m.settings.electronSymbols} checked={electronSymbols} onChange={setElectronSymbols}
              hint={m.settings.electronSymbolsHint} />
          </Field>
          {canErase ? (
            <Field>
              <FieldLabel>{m.settings.logsAndMetrics}</FieldLabel>
              <FieldDescription>{m.settings.logsAndMetricsHelp}</FieldDescription>
              <FieldLabel htmlFor="app-log-days">{m.settings.logRetention}</FieldLabel>
              <Input id="app-log-days" type="number" min={1} max={30} value={logDays} onChange={(event) => setLogDays(event.target.value)} />
              <FieldLabel htmlFor="app-log-quota">{m.settings.logQuota}</FieldLabel>
              <Input id="app-log-quota" type="number" min={0} value={logQuota} onChange={(event) => setLogQuota(event.target.value)} />
              <FieldLabel htmlFor="app-metric-quota">{m.settings.metricQuota}</FieldLabel>
              <Input id="app-metric-quota" type="number" min={0} value={metricQuota} onChange={(event) => setMetricQuota(event.target.value)} />
            </Field>
          ) : null}
          {save.error ? <FieldError>{save.error.message}</FieldError> : null}
        </FieldGroup>
        <div><Button type="submit" disabled={save.isPending}>{m.settings.save}</Button></div>
      </form>

      <IssueWebhooks orgId={orgId} siteId={siteId} canEdit={role === 'owner' || role === 'admin' || role === 'editor'} />

      <section className="flex flex-col gap-3 rounded-lg bg-card p-4" aria-label={m.ingestKeys.title}>
        <h2 className="text-sm font-medium">{m.ingestKeys.title}</h2>
        {keys.data?.keys.some((key) => !key.expires_at) ? (
          <p className="text-sm text-muted-foreground">
            {keys.data.keys.some((key) => key.key) ? pagesSiteSites.appKey.description : appsCore.install.legacy.lostKey.beforeLink}
          </p>
        ) : null}
        {keys.data?.keys.length ? <OtherZone timeZone={timezone} /> : null}
        <ul className="text-sm">
          {(keys.data?.keys ?? []).map((key) => (
            <li key={key.prefix} className="flex flex-wrap items-center justify-between gap-2 py-2">
              <PublicIngestKey value={key.key} prefix={key.prefix} />
              <span className="text-muted-foreground">
                {key.expires_at ? m.ingestKeys.createdValidUntil(date(key.created_at), date(key.expires_at)) : m.ingestKeys.created(date(key.created_at))}
              </span>
            </li>
          ))}
        </ul>
        {confirming ? (
          <div className="flex flex-wrap items-center gap-2">
            <p ref={rotateNote} tabIndex={-1} className="text-sm">{m.ingestKeys.rotateNote}</p>
            <Button type="button" disabled={rotate.isPending} onClick={() => { rotateNote.current?.focus(); rotate.mutate() }}>{m.ingestKeys.rotate}</Button>
            <Button type="button" variant="outline" onClick={() => setConfirming(false)}>{uiFlows.common.cancel}</Button>
          </div>
        ) : (
          <div>
            {/* A new app has none of these keys: there is no older one to keep for 7 days. */}
            {keys.data?.keys.length === 0
              ? <Button ref={rotateButton} type="button" variant="outline" disabled={rotate.isPending} onClick={() => rotate.mutate()}>{m.ingestKeys.createKey}</Button>
              : <Button ref={rotateButton} type="button" variant="outline" onClick={() => setConfirming(true)}>{m.ingestKeys.rotateKey}</Button>}
          </div>
        )}
        {rotate.error ? <p role="alert" className="text-sm text-destructive">{rotate.error.message}</p> : null}
      </section>
      {canErase ? (
        <section className="flex flex-col gap-3 rounded-lg bg-card p-4" aria-label={m.erase.title}>
          <h2 ref={eraseTitle} tabIndex={-1} className="text-sm font-medium">{m.erase.title}</h2>
          <p className="text-sm text-muted-foreground">
            {m.erase.description}
          </p>
          <Field data-invalid={eraseTooLong || undefined}>
            <FieldLabel htmlFor="erase-user-id">{m.erase.userId}</FieldLabel>
            <Input id="erase-user-id" value={eraseId} autoComplete="off" aria-invalid={eraseTooLong || undefined}
              aria-describedby={eraseTooLong ? 'erase-user-id-help erase-user-id-error' : 'erase-user-id-help'}
              onChange={(event) => { setEraseId(event.target.value); erase.reset(); setErasureOf(null) }} />
            <FieldDescription id="erase-user-id-help">{m.erase.userIdHelp.beforeCode} <code>setUser</code>{m.erase.userIdHelp.afterCode}</FieldDescription>
            {eraseTooLong ? <FieldError id="erase-user-id-error">{m.erase.tooLong(eraseBytes, maxUserIdBytes)}</FieldError> : null}
          </Field>
          <Field>
            <FieldLabel htmlFor="erase-install-id">{m.erase.installId}</FieldLabel>
            <Input id="erase-install-id" value={eraseInstall} maxLength={512} autoComplete="off"
              onChange={(event) => { setEraseInstall(event.target.value); erase.reset(); setErasureOf(null) }} />
            <FieldDescription>{m.erase.installIdHelp}</FieldDescription>
          </Field>
          <div>
            <Button type="button" variant="destructive" disabled={(!eraseUser && !install) || eraseTooLong || working} onClick={() => setErasing(true)}>
              {m.erase.submit}
            </Button>
          </div>
          {erase.error ? <p role="alert" className="text-sm text-destructive">{erase.error.message}</p> : null}
          {pollError ? <p role="alert" className="text-sm text-destructive">{pollError.message}</p> : null}
          {failed ? (
            <p role="alert" className="text-sm text-destructive">{failed.last_error ? m.erase.failedWith(failed.last_error) : m.erase.failed}</p>
          ) : null}
          {underWay ? (
            <p role="status" className="text-sm">
              {user && user.status !== 'done' && user.status !== 'failed' ? m.erase.running(user.bodies_deleted, user.events_anonymized) : m.erase.runningInstall}
            </p>
          ) : null}
          {erased ? (
            <p role="status" className="text-sm">
              {user ? m.erase.done(user.bodies_deleted, user.events_anonymized) : null} {erasureOf?.install ? m.erase.doneInstall : null}
            </p>
          ) : null}
          <AlertDialog open={erasing} onOpenChange={setErasing}>
            <AlertDialogContent onCloseAutoFocus={(event) => { focusInstead(event, eraseSent.current ? eraseTitle.current : null); eraseSent.current = false }}>
              <AlertDialogHeader>
                <AlertDialogTitle>{eraseUser ? m.erase.confirmTitle : m.erase.confirmTitleInstall}</AlertDialogTitle>
                <AlertDialogDescription>
                  {!eraseUser ? m.erase.confirmInstall : install ? m.erase.confirmBoth : m.erase.confirmUser}
                </AlertDialogDescription>
              </AlertDialogHeader>
              <AlertDialogFooter>
                <AlertDialogCancel>{uiFlows.common.cancel}</AlertDialogCancel>
                <AlertDialogAction variant="destructive" onClick={() => { eraseSent.current = true; erase.mutate() }}>{m.erase.confirm}</AlertDialogAction>
              </AlertDialogFooter>
            </AlertDialogContent>
          </AlertDialog>
        </section>
      ) : null}
      <AppRulesSection orgId={orgId} siteId={siteId} canEdit={role === 'owner' || role === 'admin' || role === 'editor'} />
      {issued ? <AppKeyDialog appId={publicId} ingestKey={issued} onClose={() => setIssued('')} /> : null}
    </div>
  )
}

function FilterSwitch({ id, label, hint, checked, onChange }: {
  id: string; label: string; hint: string; checked: boolean; onChange: (value: boolean) => void
}) {
  return (
    <div className="flex items-center justify-between gap-4 py-1">
      <div className="flex flex-col">
        <label className="text-sm font-medium" htmlFor={id}>{label}</label>
        <span className="text-sm text-muted-foreground">{hint}</span>
      </div>
      <Switch id={id} checked={checked} onCheckedChange={onChange} />
    </div>
  )
}
