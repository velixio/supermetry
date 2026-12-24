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
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { AppRulesSection } from '@/features/settings/AppRulesSection'
import { privateRequest } from '@/features/settings/privateApi'
import { IssueWebhooks } from '@/features/settings/IssueWebhooks'
import { fmt } from '@/lib/format'
import { focusInstead } from '@/lib/returnFocus'
import { AppKeyDialog } from '@/features/sites/AppKeyDialog'
import { rotateAppIngestKey } from '@/features/sites/api'
import { ui } from '@/messages/ui'

type AppSettings = {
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
type Erasure = {
  id: number
  status: 'pending' | 'running' | 'done' | 'failed'
  bodies_deleted: number
  events_anonymized: number
  last_error: string | null
}
const ERASURE_POLL_MS = 2000
type IngestKey = { prefix: string; created_at: string; expires_at: string | null }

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
  const [erasing, setErasing] = useState(false)
  // The button stays disabled while the server erases, so the focus goes to the title of its section.
  const eraseTitle = useRef<HTMLHeadingElement>(null)
  const eraseSent = useRef(false)
  const [erasureId, setErasureId] = useState<number | null>(null)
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
    onSuccess: (value) => { show(value); client.setQueryData(['app-settings', siteId], value) },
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

  const erase = useMutation({
    mutationFn: () => privateRequest<Erasure>('POST', `${base}/app/users/erase`, { orgId, body: { user_id: eraseId.trim() } }),
    onSuccess: (value) => {
      client.setQueryData(['app-erasure', siteId, value.id], value)
      setErasureId(value.id)
    },
    onSettled: () => setErasing(false),
  })
  // The server erases in the background; poll until the request settles.
  const erasure = useQuery({
    queryKey: ['app-erasure', siteId, erasureId],
    enabled: erasureId !== null,
    queryFn: () => privateRequest<Erasure>('GET', `${base}/app/users/erasures/${erasureId}`, { orgId }),
    refetchInterval: (query) => {
      const status = query.state.data?.status
      return status === 'done' || status === 'failed' ? false : ERASURE_POLL_MS
    },
  })
  const progress = erasureId !== null ? erasure.data : undefined
  const working = erase.isPending || progress?.status === 'pending' || progress?.status === 'running'

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    save.mutate()
  }

  const m = pagesSettingsApp
  const date = (value: string) => fmt.date(value, timezone)
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={ui.sidebar.subPages.app} />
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
        <ul className="text-sm">
          {(keys.data?.keys ?? []).map((key) => (
            <li key={key.prefix} className="flex flex-wrap items-center justify-between gap-2 py-2">
              <code>{`smk_${key.prefix}…`}</code>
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
          <div><Button ref={rotateButton} type="button" variant="outline" onClick={() => setConfirming(true)}>{m.ingestKeys.rotateKey}</Button></div>
        )}
        {rotate.error ? <p role="alert" className="text-sm text-destructive">{rotate.error.message}</p> : null}
      </section>
      {canErase ? (
        <section className="flex flex-col gap-3 rounded-lg bg-card p-4" aria-label={m.erase.title}>
          <h2 ref={eraseTitle} tabIndex={-1} className="text-sm font-medium">{m.erase.title}</h2>
          <p className="text-sm text-muted-foreground">
            {m.erase.description}
          </p>
          <Field>
            <FieldLabel htmlFor="erase-user-id">{m.erase.userId}</FieldLabel>
            <Input id="erase-user-id" value={eraseId} maxLength={512} autoComplete="off"
              onChange={(event) => { setEraseId(event.target.value); erase.reset(); setErasureId(null) }} />
            <FieldDescription>{m.erase.userIdHelp.beforeCode} <code>setUser</code>{m.erase.userIdHelp.afterCode}</FieldDescription>
          </Field>
          <div>
            <Button type="button" variant="destructive" disabled={!eraseId.trim() || working} onClick={() => setErasing(true)}>
              {m.erase.submit}
            </Button>
          </div>
          {erase.error ? <p role="alert" className="text-sm text-destructive">{erase.error.message}</p> : null}
          {erasure.error ? <p role="alert" className="text-sm text-destructive">{erasure.error.message}</p> : null}
          {progress?.status === 'failed' ? (
            <p role="alert" className="text-sm text-destructive">{progress.last_error ? m.erase.failedWith(progress.last_error) : m.erase.failed}</p>
          ) : null}
          {progress && (progress.status === 'pending' || progress.status === 'running') ? (
            <p role="status" className="text-sm">
              {m.erase.running(progress.bodies_deleted, progress.events_anonymized)}
            </p>
          ) : null}
          {progress?.status === 'done' ? (
            <p role="status" className="text-sm">
              {m.erase.done(progress.bodies_deleted, progress.events_anonymized)}
            </p>
          ) : null}
          <AlertDialog open={erasing} onOpenChange={setErasing}>
            <AlertDialogContent onCloseAutoFocus={(event) => { focusInstead(event, eraseSent.current ? eraseTitle.current : null); eraseSent.current = false }}>
              <AlertDialogHeader>
                <AlertDialogTitle>{m.erase.confirmTitle}</AlertDialogTitle>
                <AlertDialogDescription>
                  {m.erase.confirmBody}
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
