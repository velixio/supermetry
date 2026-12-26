import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { useMemo } from 'react'

import { PageHeader } from '@/components/PageHeader'
import { subPageLabel } from '@/components/Sidebar'
import { OtherZone } from '@/components/TimesIn'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { CopyButton } from '@/features/settings/InstallRecipes'
import { privateRequest } from '@/features/settings/privateApi'
import { appsCore } from '@/messages/appsCore'

import { CreateFirstDsn, dsnOf, DsnKeys, OtlpSetup, PrimaryDsn, useDsnKeys } from './DsnKeys'
import { dsnPlaceholder, otelEnvSnippet, otlpEndpoint, sdkSnippets, sentryLogsSnippet, tracingSnippets } from './sdkSnippets'
import { TestReportCheck } from './TestReportCheck'
import { UploadTokenSection } from './UploadTokenSection'
import { fmt } from '@/lib/format'

type IngestKey = { prefix: string; created_at: string; expires_at: string | null }

const sdkURL = 'https://github.com/velixio/supermetry/tree/main/sdk'
const migrateURL = 'https://github.com/velixio/supermetry/blob/main/docs/guide/migrate-from-sentry.md'
const guideURL = 'https://github.com/velixio/supermetry/blob/main/docs/guide/apps.md'
const keyPlaceholder = '<your key>'

/** Setup code for each client kit, with this app's ID and host filled in. The key stays a placeholder: it is shown only once. */
export function appInstallSnippets(appId: string, host: string) {
  const typescript = `import { init, startSession, captureException, flush } from "@supermetry/app-health";

init({
  appId: "${appId}",
  ingestKey: "${keyPlaceholder}",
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
    ingest_key="${keyPlaceholder}",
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
X-Supermetry-Key: ${keyPlaceholder}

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

export function AppInstallationPage({ org, site, orgId, siteId, publicId, timezone }: { org: string; site: string; orgId: number; siteId: number; publicId: string; timezone: string }) {
  const t = appsCore.install
  const host = window.location.origin
  const snippets = useMemo(() => appInstallSnippets(publicId, host), [publicId, host])
  const dsnKeys = useDsnKeys(orgId, siteId)
  const primary = dsnKeys.data?.keys[0]
  const dsn = primary ? dsnOf(primary, siteId) : dsnPlaceholder
  const sdks = useMemo(() => sdkSnippets(dsn), [dsn])
  const tracing = useMemo(() => tracingSnippets(), [])
  const keys = useQuery({
    queryKey: ['app-ingest-keys', siteId],
    queryFn: () => privateRequest<{ keys: IngestKey[] }>('GET', `/api/private/sites/${siteId}/ingest-keys`, { orgId }),
  })
  const fields = [
    { label: t.legacy.appId, value: publicId, copy: t.legacy.copyAppId },
    { label: t.legacy.host, value: host, copy: t.legacy.copyHost },
  ]
  return (
    <div className="flex min-w-0 flex-col gap-8">
      <PageHeader title={subPageLabel('installation')} />
      <section aria-labelledby="app-dsn-title" className="flex min-w-0 flex-col gap-3">
        <h2 id="app-dsn-title" className="text-lg font-semibold">{t.dsn.title}</h2>
        <p className="text-sm text-muted-foreground">
          {t.dsn.intro}
        </p>
        {dsnKeys.isPending ? <p role="status" className="text-sm text-muted-foreground">{t.dsn.loading}</p> : null}
        {dsnKeys.isError ? <p role="alert" className="text-sm text-destructive">{dsnKeys.error.message}</p> : null}
        {primary ? <PrimaryDsn dsn={dsn} /> : null}
        {dsnKeys.isSuccess && !primary ? <CreateFirstDsn orgId={orgId} siteId={siteId} /> : null}
      </section>

      <section aria-labelledby="app-sdk-title" className="flex min-w-0 flex-col gap-3">
        <h2 id="app-sdk-title" className="text-lg font-semibold">{t.sdk.title}</h2>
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
      </section>

      <section aria-labelledby="app-traces-title" className="flex min-w-0 flex-col gap-3">
        <h2 id="app-traces-title" className="text-lg font-semibold">{t.traces.title}</h2>
        <OtlpSetup endpoint={otlpEndpoint(host, siteId)} apiKey={primary?.public_key} />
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
      </section>

      <section aria-labelledby="app-keys-title" className="flex min-w-0 flex-col gap-3">
        <h2 id="app-keys-title" className="text-lg font-semibold">{t.keysTitle}</h2>
        {dsnKeys.isSuccess ? <DsnKeys orgId={orgId} siteId={siteId} timezone={timezone} keys={dsnKeys.data.keys} /> : null}
      </section>

      <UploadTokenSection org={org} orgId={orgId} siteId={siteId} />

      {/* Without a DSN key there is nothing to send with; the top of the page says so. */}
      {primary ? (
        <section aria-labelledby="app-check-title" className="flex min-w-0 flex-col gap-3">
          <h2 id="app-check-title" className="text-lg font-semibold">{t.checkTitle}</h2>
          {/* Keyed by app: switching apps restarts the check instead of keeping the last app's result. */}
          <TestReportCheck key={siteId} appId={publicId} siteId={siteId} timezone={timezone} dsn={dsn} />
        </section>
      ) : null}

      <details className="group min-w-0 rounded-lg bg-card p-4">
        <summary className="cursor-pointer text-lg font-semibold">{t.legacy.summary}</summary>
        <div className="mt-4 flex min-w-0 flex-col gap-8">
          <p className="text-sm text-muted-foreground">{t.legacy.intro}</p>
        <section aria-labelledby="app-details-title" className="flex min-w-0 flex-col gap-3">
          <h2 id="app-details-title" className="text-lg font-semibold">{t.legacy.detailsTitle}</h2>
          <p className="text-sm text-muted-foreground">
            {t.legacy.detailsIntro.beforeHeaderName} <code>X-Supermetry-Key</code> {t.legacy.detailsIntro.afterHeaderName}
          </p>
          <dl className="grid min-w-0 gap-3 sm:grid-cols-2">
            {fields.map((field) => (
              <div key={field.label} className="flex min-w-0 flex-col gap-2 rounded-lg bg-muted/40 p-3">
                <dt className="text-sm font-medium">{field.label}</dt>
                <dd className="min-w-0 break-all rounded-md bg-muted px-3 py-2 font-mono text-sm select-all" aria-label={field.label}>{field.value}</dd>
                <dd><CopyButton value={field.value} label={field.copy} /></dd>
              </div>
            ))}
            <div className="flex min-w-0 flex-col gap-2 rounded-lg bg-muted/40 p-3 sm:col-span-2">
              <dt className="text-sm font-medium">{t.legacy.ingestKey}</dt>
              <dd className="flex flex-wrap gap-2 font-mono text-sm">
                {(keys.data?.keys ?? []).map((key) => (
                  <span key={key.prefix} className="flex items-center gap-2">
                    <code className="rounded-md bg-muted px-3 py-2">{`smk_${key.prefix}…`}</code>
                    {key.expires_at ? <span className="font-sans text-xs text-muted-foreground">{t.legacy.validUntil(fmt.dateTime(key.expires_at, timezone))}</span> : null}
                  </span>
                ))}
                {keys.isSuccess && keys.data.keys.length === 0 ? <span className="font-sans text-muted-foreground">{t.legacy.noActiveKey}</span> : null}
              </dd>
              {keys.data?.keys.some((key) => key.expires_at) ? <dd><OtherZone timeZone={timezone} /></dd> : null}
              <dd className="text-sm text-muted-foreground">
                {keys.data?.keys.length === 0 ? (
                  <Link className="font-medium text-foreground underline" to="/app/$org/$site/settings/app" params={{ org, site }}>{t.legacy.createKey}</Link>
                ) : <>
                  {t.legacy.lostKey.beforeLink}{' '}
                  <Link className="font-medium text-foreground underline" to="/app/$org/$site/settings/app" params={{ org, site }}>{t.legacy.lostKey.link}</Link>
                  {t.legacy.lostKey.afterLink}
                </>}
              </dd>
            </div>
          </dl>
        </section>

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
        </div>
      </details>
    </div>
  )
}
