import type { components } from '@/lib/api.gen'
import { ChevronDown, LockKeyhole, BookOpen, Activity, Terminal, CircleCheck } from 'lucide-react'
import { InstallationValue } from './InstallationValue'
import { pagesSiteSites } from '@/messages/pagesSiteSites'
import { appsMoreSetup } from '@/messages/appsMoreSetup'
import { Button } from '@/components/ui/button'
import { pagesSettingsApp } from '@/messages/pagesSettingsApp'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'

import { PageHeader } from '@/components/PageHeader'
import { subPageLabel } from '@/components/Sidebar'
import { OtherZone } from '@/components/TimesIn'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { CopyButton } from '@/features/settings/InstallRecipes'
import { privateRequest } from '@/features/settings/privateApi'
import { appsCore } from '@/messages/appsCore'

import { CreateFirstDsn, dsnOf, DsnKeys, OtlpHelp, useDsnKeys } from './DsnKeys'
import { dsnPlaceholder, otelEnvSnippet, otlpEndpoint, sdkSnippets, sentryLogsSnippet, tracingSnippets } from './sdkSnippets'
import { TestReportCheck } from './TestReportCheck'
import { UploadTokenSection } from './UploadTokenSection'
import { fmt } from '@/lib/format'

type IngestKey = components['schemas']['AppIngestKeyList']['keys'][number]

const sdkURL = 'https://github.com/velixio/supermetry/tree/main/sdk'
const migrateURL = 'https://github.com/velixio/supermetry/blob/main/docs/guide/migrate-from-sentry.md'
const guideURL = 'https://github.com/velixio/supermetry/blob/main/docs/guide/apps.md'

/** Setup code for each client kit, with this app's ID and host filled in. Older keys need a placeholder. */
export function appInstallSnippets(appId: string, host: string, ingestKey = '<your key>') {
  const typescript = `import { init, startSession, captureException, flush } from "@supermetry/app-health";

init({
  appId: "${appId}",
  ingestKey: "${ingestKey}",
  host: "${host}",
  release: "1.0.0",                // your app's version
  environment: "production",
});
startSession();                    // once per run: powers crash-free sessions

// Node and the Electron main process:
process.on("uncaughtException", async (err) => {
  captureException(err, { handled: false, level: "fatal" });
  await flush(2000);
  process.exit(1);
});

// Browsers and the Electron renderer use this instead:
// window.addEventListener("error", (e) => captureException(e.error, { handled: false }));`
  const python = `import supermetry_apps as sm

sm.init(
    app_id="${appId}",
    ingest_key="${ingestKey}",
    host="${host}",
    release="1.0.0",             # your app's version
    environment="production",
)
sm.start_session()               # once per run: powers crash-free sessions

try:
    risky()
except Exception as err:
    sm.capture_exception(err, handled=True)

sm.flush(2.0)                    # before exit`
  const http = `POST ${host}/api/public/v1/app-events
Content-Type: application/json
X-Supermetry-Key: ${ingestKey}

{
  "site": "${appId}",
  "events": [
    { "id": "<random 32 hex>", "kind": "crash", "release": "1.0.0",
      "platform": "linux", "error_type": "SegFault", "frames": "main.c:42 render" }
  ]
}`
  return { typescript, python, http }
}

/** How to get each kit into a project; neither is on npm or PyPI yet. */
const kitInstall = {
  typescript: `git clone --depth 1 https://github.com/velixio/supermetry
cd supermetry/sdk/typescript
npm install && npm run build && npm pack
# then, in your app:
npm install /path/to/supermetry/sdk/typescript/supermetry-app-health-*.tgz`,
  python: 'pip install "git+https://github.com/velixio/supermetry#subdirectory=sdk/python"',
} as const

const kits = [
  { value: 'typescript', label: 'TypeScript', folder: 'typescript', install: kitInstall.typescript },
  { value: 'python', label: 'Python', folder: 'python', install: kitInstall.python },
  { value: 'http', label: 'HTTP', folder: '', install: '' },
] as const

function Guide({ title, icon, children, lazy = false }: { title: string; icon: ReactNode; children: ReactNode; lazy?: boolean }) {
  const [opened, setOpened] = useState(false)
  return (
    <details className="group min-w-0" onToggle={(event) => { if (lazy && event.currentTarget.open) setOpened(true) }}>
      <summary className="flex cursor-pointer list-none items-center gap-3 px-4 py-3 text-sm font-medium hover:bg-muted/50 [&_svg]:size-4">
        {icon}{title}<ChevronDown className="ms-auto transition-transform group-open:rotate-180" />
      </summary>
      <div className="flex min-w-0 flex-col gap-3 p-4 pt-1">{!lazy || opened ? children : null}</div>
    </details>
  )
}

function CreateIngestKey({ orgId, siteId }: { orgId: number; siteId: number }) {
  const client = useQueryClient()
  const button = useRef<HTMLButtonElement>(null)
  // Keep focus on the pending button until the refreshed list replaces it.
  useLayoutEffect(() => {
    const trigger = button.current
    const heading = document.getElementById('app-dsn-title')
    return () => {
      if (trigger && document.activeElement === trigger) heading?.focus()
    }
  }, [])
  const create = useMutation({
    mutationFn: () => privateRequest('POST', `/api/private/sites/${siteId}/ingest-keys?create_only=true`, { orgId }),
    onSettled: () => client.invalidateQueries({ queryKey: ['app-ingest-keys', siteId] }),
  })
  return (
    <>
      <Button ref={button} type="button" className="ms-auto" size="sm" variant="outline" aria-disabled={create.isPending}
        onClick={() => { if (!create.isPending) create.mutate() }}>
        {pagesSettingsApp.ingestKeys.createKey}
      </Button>
      {create.isError && <span role="alert" className="text-destructive">{create.error.message}</span>}
    </>
  )
}

export function AppInstallationPage({ org, site, orgId, siteId, publicId, timezone }: { org: string; site: string; orgId: number; siteId: number; publicId: string; timezone: string }) {
  const t = appsCore.install
  const host = window.location.origin
  const dsnKeys = useDsnKeys(orgId, siteId)
  const [selected, setSelected] = useState('')
  const primary = dsnKeys.data?.keys.find((item) => item.public_key === selected) ?? dsnKeys.data?.keys[0]
  const dsn = primary ? dsnOf(primary, siteId) : dsnPlaceholder
  const sdks = useMemo(() => sdkSnippets(dsn), [dsn])
  const tracing = useMemo(() => tracingSnippets(), [])
  const keys = useQuery({
    queryKey: ['app-ingest-keys', siteId],
    queryFn: () => privateRequest<{ keys: IngestKey[] }>('GET', `/api/private/sites/${siteId}/ingest-keys`, { orgId }),
  })
  const current = keys.data?.keys.find((key) => !key.expires_at)
  const currentKey = current?.key
  const snippets = useMemo(() => appInstallSnippets(publicId, host, currentKey), [publicId, host, currentKey])
  const previous = keys.data?.keys.filter((key): key is IngestKey & { expires_at: string } => !!key.expires_at) ?? []
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader title={subPageLabel('installation')} />
      <section aria-labelledby="app-dsn-title" className="flex min-w-0 flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 id="app-dsn-title" tabIndex={-1} className="text-lg font-semibold">{t.connections}</h2>
          {dsnKeys.isSuccess && <DsnKeys key={siteId} orgId={orgId} siteId={siteId} timezone={timezone} keys={dsnKeys.data.keys} onCreated={(key) => setSelected(key.public_key)} />}
        </div>
        {dsnKeys.isPending && <p role="status">{t.dsn.loading}</p>}
        {dsnKeys.isError && <p role="alert" className="text-sm text-destructive">{dsnKeys.error.message}</p>}
        {dsnKeys.isSuccess && !primary && <CreateFirstDsn orgId={orgId} siteId={siteId} />}
        {primary && dsnKeys.data && dsnKeys.data.keys.length > 1 && (
          <label className="flex flex-wrap items-center gap-2 text-sm">
            {t.keysTitle}
            <select className="max-w-full rounded-md border bg-background px-2 py-1" value={primary.public_key} onChange={(e) => setSelected(e.target.value)}>
              {dsnKeys.data.keys.map((item) => <option key={item.public_key} value={item.public_key}>{item.label ? item.label + ' · ' : ''}{item.prefix}</option>)}
            </select>
          </label>
        )}
        <div className="min-w-0 divide-y overflow-hidden rounded-xl border bg-card">
          {primary && <InstallationValue label={appsCore.dsnKeys.dsn} purpose="Sentry SDK" value={dsn} copyLabel={appsCore.dsnKeys.copyDsn} />}
          <InstallationValue label={appsCore.otlp.endpoint} purpose="OpenTelemetry" value={otlpEndpoint(host, siteId)} copyLabel={appsCore.otlp.copyUrl} />
          {primary && <InstallationValue label={appsCore.otlp.key} purpose="OpenTelemetry" value={primary.public_key} copyLabel={appsCore.otlp.copyKey} />}
          {currentKey ? (
            <InstallationValue label={t.legacy.ingestKey} purpose={t.legacy.summary} value={currentKey} copyLabel={pagesSiteSites.appKey.copyKey} />
          ) : (
            <div className="flex flex-wrap items-center gap-3 px-4 py-3 text-sm">
              <span className="font-medium">{t.legacy.ingestKey} · {t.legacy.summary}</span>
              {keys.isError && <span role="alert" className="text-destructive">{keys.error.message}</span>}
              {keys.isSuccess && (current ? (
                <div className="text-muted-foreground">
                  <code dir="ltr">{`smk_${current.prefix}…`}</code> {t.legacy.lostKey.beforeLink}{' '}
                  <Link className="text-foreground underline" to="/app/$org/$site/settings/app" params={{ org, site }}>{t.legacy.lostKey.link}</Link>
                  {t.legacy.lostKey.afterLink}
                </div>
              ) : <CreateIngestKey key={siteId} orgId={orgId} siteId={siteId} />)}
            </div>
          )}
          {previous.length > 0 && <div className="px-4 py-2 text-xs text-muted-foreground">
            {previous.map((key) => <p key={key.prefix}><code>{`smk_${key.prefix}…`}</code> {t.legacy.validUntil(fmt.dateTime(key.expires_at, timezone))}</p>)}
            <OtherZone timeZone={timezone} />
          </div>}
          <InstallationValue label={t.legacy.appId} value={publicId} copyLabel={t.legacy.copyAppId} />
          <InstallationValue label={t.legacy.host} value={host} copyLabel={t.legacy.copyHost} />
        </div>
        <div className="rounded-xl border bg-card">
          <Guide title={appsMoreSetup.uploadToken.title + ' · ' + t.privateToken} icon={<LockKeyhole />}>
            <UploadTokenSection key={siteId} org={org} orgId={orgId} siteId={siteId} />
          </Guide>
        </div>
      </section>
      <section aria-labelledby="app-guides" className="flex min-w-0 flex-col gap-3">
        <h2 id="app-guides" className="text-lg font-semibold">{t.guides}</h2>
        <div className="min-w-0 divide-y overflow-hidden rounded-xl border bg-card">
          <Guide title={t.sdk.title} icon={<BookOpen />}>
            <p className="text-sm text-muted-foreground">
              {t.sdk.intro.beforeRelease} <code>release</code> {t.sdk.intro.beforeInit} <code>Sentry.init</code>{t.sdk.intro.afterInit}
            </p>
            <p className="text-sm text-muted-foreground">
              {t.sdk.appOpens.beforeRelease} <code>release</code> {t.sdk.appOpens.beforeTrack} <code>track()</code> {t.sdk.appOpens.betweenTrackAndScreen} <code>screen()</code> {t.sdk.appOpens.afterScreen}
            </p>
            <Tabs defaultValue="browser" className="min-w-0">
              <TabsList className="group-data-[orientation=horizontal]/tabs:h-auto flex-wrap justify-start">
                {sdks.map((sdk) => <TabsTrigger key={sdk.value} value={sdk.value}>{sdk.label}</TabsTrigger>)}
              </TabsList>
              {sdks.map((sdk) => (
                <TabsContent key={sdk.value} value={sdk.value} className="flex min-w-0 flex-col gap-3">
                  <p className="text-sm text-muted-foreground">{sdk.note}</p>
                  <pre role="group" className="max-h-96 overflow-auto rounded-lg bg-muted p-3 text-xs" dir="ltr" tabIndex={0} aria-label={t.sdk.setupLabel(sdk.label)}><code>{sdk.code}</code></pre>
                  <CopyButton value={sdk.code} label={t.sdk.copyCode(sdk.label)} />
                </TabsContent>
              ))}
            </Tabs>
            <p className="text-sm text-muted-foreground">
              {t.sdk.migration.beforeLink}{' '}
              <a className="font-medium text-foreground underline" href={migrateURL} target="_blank" rel="noreferrer">{t.sdk.migration.link}</a>{t.sdk.migration.afterLink}
            </p>
          </Guide>
          <Guide title={t.traces.title} icon={<Activity />}>
            <OtlpHelp apiKey={primary?.public_key} />
            <p className="text-sm text-muted-foreground">
              {t.traces.logsHelp.beforeLogsPath} <code>/v1/logs</code> {t.traces.logsHelp.betweenPaths} <code>/v1/metrics</code> {t.traces.logsHelp.afterPaths}
            </p>
            <p className="text-sm text-muted-foreground">{t.traces.sentryLogs.intro}</p>
            <pre role="group" aria-label={t.traces.sentryLogs.codeLabel} dir="ltr" tabIndex={0} className="overflow-auto rounded-md bg-muted p-3 text-xs"><code>{sentryLogsSnippet}</code></pre>
            <div className="flex flex-col gap-1 text-sm text-muted-foreground">
              <p>{t.traces.sentryLogs.older}</p>
              <ul className="list-disc ps-5">
                <li>{t.traces.sentryLogs.javascript} <code dir="ltr">enableLogs: true</code></li>
                <li>{t.traces.sentryLogs.python} <code dir="ltr">enable_logs=True</code></li>
              </ul>
            </div>
            <Tabs defaultValue="env" className="min-w-0">
              <TabsList className="group-data-[orientation=horizontal]/tabs:h-auto flex-wrap justify-start">
                <TabsTrigger value="env">OpenTelemetry</TabsTrigger>
                {tracing.map((item) => <TabsTrigger key={item.value} value={`sentry-${item.value}`}>{item.label}</TabsTrigger>)}
              </TabsList>
              <TabsContent value="env" className="min-w-0">
                <pre role="group" aria-label={t.sdk.setupLabel('OpenTelemetry')} dir="ltr" tabIndex={0} className="overflow-auto rounded-md bg-muted p-3 text-xs"><code>{otelEnvSnippet(otlpEndpoint(host, siteId), primary?.public_key ?? '<key>')}</code></pre>
              </TabsContent>
              {tracing.map((item) => (
                <TabsContent key={item.value} value={`sentry-${item.value}`} className="min-w-0">
                  <pre role="group" aria-label={t.sdk.setupLabel(item.label)} dir="ltr" tabIndex={0} className="overflow-auto rounded-md bg-muted p-3 text-xs"><code>{item.code}</code></pre>
                </TabsContent>
              ))}
            </Tabs>
          </Guide>
          {primary && (
            <Guide lazy title={t.checkTitle} icon={<CircleCheck />}>
              <TestReportCheck key={siteId + dsn} appId={publicId} siteId={siteId} timezone={timezone} dsn={dsn} />
            </Guide>
          )}
          <Guide title={t.legacy.summary} icon={<Terminal />}>
            <p className="text-sm text-muted-foreground">{t.legacy.intro}</p>
            <p className="text-sm text-muted-foreground">
              {t.legacy.detailsIntro.beforeHeaderName} <code>X-Supermetry-Key</code> {t.legacy.detailsIntro.afterHeaderName}
            </p>
            <section aria-labelledby="app-kit-title" className="flex min-w-0 flex-col gap-3">
              <h2 id="app-kit-title" className="text-lg font-semibold">{t.legacy.kitTitle}</h2>
              <p className="text-sm text-muted-foreground">
                {t.legacy.kitIntro.beforeRepoLink}{' '}
                <a className="font-medium text-foreground underline" href={sdkURL} target="_blank" rel="noreferrer">{t.legacy.kitIntro.repoLink}</a>
                {t.legacy.kitIntro.beforeGuideLink}{' '}
                <a className="font-medium text-foreground underline" href={guideURL} target="_blank" rel="noreferrer">{t.legacy.kitIntro.guideLink}</a>{t.legacy.kitIntro.afterGuideLink}
              </p>
              <Tabs defaultValue="typescript" className="min-w-0">
                <TabsList>
                  {kits.map((kit) => <TabsTrigger key={kit.value} value={kit.value}>{kit.label}</TabsTrigger>)}
                </TabsList>
                {kits.map((kit) => (
                  <TabsContent key={kit.value} value={kit.value} className="flex min-w-0 flex-col gap-3">
                    <p className="text-sm text-muted-foreground">
                      {t.legacy.kitNotes[kit.value]}
                      {kit.folder ? <> {t.legacy.kitFolder.beforeLink} <a className="underline" href={`${sdkURL}/${kit.folder}`} target="_blank" rel="noreferrer"><code>sdk/{kit.folder}</code></a>{t.legacy.kitFolder.afterLink}</> : null}
                    </p>
                    {kit.install ? (
                      <>
                        <h3 className="text-sm font-medium">{t.legacy.installHeading}</h3>
                        <pre role="group" className="overflow-auto rounded-lg bg-muted p-3 text-xs" dir="ltr" tabIndex={0} aria-label={t.legacy.installLabel(kit.label)}><code>{kit.install}</code></pre>
                        <CopyButton value={kit.install} label={t.legacy.copyInstall(kit.label)} />
                        <h3 className="text-sm font-medium">{t.legacy.setUpHeading}</h3>
                      </>
                    ) : null}
                    <pre role="group" className="max-h-96 overflow-auto rounded-lg bg-muted p-3 text-xs" dir="ltr" tabIndex={0} aria-label={t.sdk.setupLabel(kit.label)}><code>{snippets[kit.value]}</code></pre>
                    <CopyButton value={snippets[kit.value]} label={t.sdk.copyCode(kit.label)} />
                  </TabsContent>
                ))}
              </Tabs>
            </section>
          </Guide>
        </div>
      </section>
    </div>
  )
}
