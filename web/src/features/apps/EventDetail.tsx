import { useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'

import { ErrorState } from '@/components/ErrorState'
import { InfoTip } from '@/components/InfoTip'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { OtherZone } from '@/components/TimesIn'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { privateRequest } from '@/features/settings/privateApi'
import type { components } from '@/lib/api.gen'
import { isQueryTimeout } from '@/lib/apiProblem'
import { appsCore } from '@/messages/appsCore'

import { Attachments, type AttachmentSource } from './Attachments'
import { crumbTime, frameLabel, hasReadableSource, readBody, show, type BodyException, type BodyFrame } from './eventBody'
import { timeInZone } from './format'

export type AppEventBody = components['schemas']['AppEventBody']

export function useAppEvent(siteId: number, eventId: string, options: { retry?: boolean } = {}) {
  return useQuery({ ...options, queryKey: ['app-event', siteId, eventId], queryFn: ({ signal }) => privateRequest<AppEventBody>('GET', `/api/private/sites/${siteId}/app/events/${encodeURIComponent(eventId)}`, { signal }) })
}

/** The lines around a frame, numbered when the frame's own line is known. */
function SourceLines({ frame }: { frame: BodyFrame }) {
  const before = frame.pre_context ?? []
  const first = frame.lineno ? frame.lineno - before.length : 0
  return (
    <pre dir="ltr" role="group" tabIndex={0} aria-label={appsCore.event.frame.source(frameLabel(frame))} className="mt-1 overflow-auto whitespace-pre rounded text-foreground"><code>{[...before, frame.context_line, ...(frame.post_context ?? [])].map((line, i) => (
      <span key={i} data-current={i === before.length ? 'true' : undefined} className={i === before.length ? 'font-semibold' : 'text-muted-foreground'}>
        {first > 0 ? <span className="me-3 inline-block min-w-8 select-none text-end tabular-nums">{first + i}</span> : null}
        {line}{'\n'}
      </span>
    ))}</code></pre>
  )
}

export function Frame({ frame }: { frame: BodyFrame }) {
  const t = appsCore.event.frame
  const inApp = frame.in_app === true
  return (
    <li data-in-app={inApp ? 'true' : 'false'} className={`rounded-md px-3 py-2 font-mono text-xs ${inApp ? 'bg-chart-1/10' : 'bg-muted/40 text-muted-foreground'}`}>
      <div className="flex flex-wrap items-center gap-2">
        <span dir="ltr" className={`min-w-0 [overflow-wrap:anywhere] ${inApp ? 'font-semibold text-foreground' : ''}`}>{frameLabel(frame)}</span>
        {frame.function ? <span className="min-w-0 [overflow-wrap:anywhere]">{t.inFunction(frame.function)}</span> : null}
        {inApp ? <Badge variant="secondary">{t.inApp}</Badge> : null}
        {frame.trust && frame.trust !== 'context' && frame.trust !== 'cfi' ? <Badge variant="outline" title={t.inexactTip}>{frame.trust === 'fp' ? t.framePointer : t.stackScan}</Badge> : null}
      </div>
      {frame.context_line ? <SourceLines frame={frame} /> : null}
    </li>
  )
}

function ExceptionBlock({ exception, index, total }: { exception: BodyException; index: number; total: number }) {
  const t = appsCore.event.exception
  // A message's stack comes from a thread: it has no type or value of its own, and the message has its own card.
  const stackOnly = Boolean(exception.thread) && !exception.type && !exception.value
  const frames = [...(exception.frames ?? [])].reverse() // Sentry sends oldest first; show the crash site on top.
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2 text-base">
          {exception.type || (stackOnly ? exception.thread?.name || t.framesForUntyped : t.fallbackType)}
          {exception.mechanism?.handled === false ? <Badge variant="destructive">{t.unhandled}</Badge> : null}
          {exception.mechanism?.type ? <Badge variant="outline">{exception.mechanism.type}</Badge> : null}
        </CardTitle>
        <CardDescription>
          {exception.value || (stackOnly ? null : t.noMessage)}
          {total > 1 ? <span className="ms-2">· {index === 0 ? t.causeChain : t.cause(index)}</span> : null}
        </CardDescription>
      </CardHeader>
      <CardContent>
        {frames.length === 0 ? <p className="text-sm text-muted-foreground">{t.noFrames}</p> : <ul className="flex flex-col gap-1" aria-label={exception.type ? t.framesFor(exception.type) : t.framesForUntyped}>{frames.map((frame, i) => <Frame key={i} frame={frame} />)}</ul>}
      </CardContent>
    </Card>
  )
}

const sourceMapsGuideURL = 'https://github.com/velixio/supermetry/blob/main/docs/guide/source-maps.md'

function SourceMapsBanner({ status, release }: { status: string; release: string }) {
  if (status !== 'missing' && status !== 'partial') return null
  const t = appsCore.event.sourceMaps
  return (
    <div role="status" aria-label={t.label} className="rounded-md bg-muted/50 px-3 py-2 text-sm">
      <p className="font-medium wrap-anywhere">{status === 'missing' ? (release ? t.missingForRelease(release) : t.missingForThisRelease) : (release ? t.partialForRelease(release) : t.partialForThisRelease)}</p>
      <p className="mt-1 text-muted-foreground">{t.minifiedUntilUploaded} <a className="font-medium text-foreground underline" href={sourceMapsGuideURL}>{t.upload}</a></p>
    </div>
  )
}

const debugFilesGuideURL = 'https://github.com/velixio/supermetry/blob/main/docs/guide/apps.md'

/** Id shortened for reading: the first 8 characters then an ellipsis. */
const shortId = (id: string) => `${id.slice(0, 8)}…`

/** Native and JVM events: names the debug files or ProGuard mappings that were not uploaded. */
function MissingSymbolsBanner({ missing, status, settings }: { missing: { kind?: string; debug_id?: string; code_file?: string }[]; status: string; settings?: { org: string; site: string } }) {
  const t = appsCore.event.missingSymbols
  return (
    <div role="status" aria-label={t.label} className="rounded-md bg-muted/50 px-3 py-2 text-sm">
      <p className="font-medium wrap-anywhere">{status === 'partial' ? t.partial : t.notSymbolicated}</p>
      <ul className="mt-1 flex flex-col gap-1">
        {missing.map((m) => (
          <li key={`${m.kind}-${m.debug_id}`}>
            {m.kind === 'proguard'
              ? <>{t.proguardBeforeCommand(shortId(m.debug_id ?? ''))} <code>sentry-cli upload-proguard</code>{t.afterCommand}</>
              : <>{m.code_file ? t.debugFileBeforeCommand(m.code_file, shortId(m.debug_id ?? '')) : t.unnamedDebugFileBeforeCommand(shortId(m.debug_id ?? ''))} <code>sentry-cli debug-files upload</code>{t.afterCommand}</>}
          </li>
        ))}
      </ul>
      <p className="mt-1 text-muted-foreground">{t.resolveAfterUpload} {settings ? <><Link className="font-medium text-foreground underline" to="/app/$org/$site/settings/symbols" params={settings}>{t.symbolsSettings}</Link>{' · '}</> : null}<a className="font-medium text-foreground underline" href={debugFilesGuideURL}>{t.uploadGuide}</a></p>
    </div>
  )
}

/** Says which source maps or debug files are missing, if any, or that the server could not find out. Frames that already show their source need no source map. */
export function UnresolvedFramesBanner({ view, settings }: { view: ReturnType<typeof readBody>; settings?: { org: string; site: string } }) {
  if (view.unfinished) return <p role="status" className="rounded-md bg-muted/50 px-3 py-2 text-sm">{appsCore.event.lookupUnfinished}</p>
  if ((view.symbolication === 'missing' || view.symbolication === 'partial') && view.missingDebug.length > 0) return <MissingSymbolsBanner missing={view.missingDebug} status={view.symbolication} settings={settings} />
  // Without any frame, as for a crash dump that could not be read, there is nothing that a source map could resolve.
  if (!view.exceptions.some((exception) => exception.frames.length > 0)) return null
  return hasReadableSource(view.exceptions) ? null : <SourceMapsBanner status={view.symbolication} release={view.release} />
}

function KeyValues({ entries }: { entries: [string, unknown][] }) {
  return (
    <dl className="grid grid-cols-[minmax(6rem,auto)_1fr] gap-x-4 gap-y-1 text-sm">
      {entries.map(([key, value]) => (
        <div key={key} className="contents"><dt className="min-w-0 wrap-anywhere text-muted-foreground">{key}</dt><dd className="min-w-0 break-words">{show(value)}</dd></div>
      ))}
    </dl>
  )
}

function canResolve(body: unknown, view: ReturnType<typeof readBody>) {
  const stored = body as { platform?: string; missing_debug?: unknown[] } | null
  const [mapping] = view.missingDebug
  if ((stored?.platform !== 'java' && stored?.platform !== 'android') || view.symbolication !== 'missing' || view.unfinished ||
      stored.missing_debug?.length !== 1 || mapping?.kind !== 'proguard' ||
      !/^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$/.test(mapping.debug_id ?? '')) return false
  const frames = view.exceptions.flatMap((exception) => exception.frames)
  if (frames.length > 256 || !frames.some((frame) => frame?.module)) return false
  return !frames.some((frame: BodyFrame & { abs_path?: string; instruction_addr?: string }) =>
    frame?.abs_path || frame?.instruction_addr || frame?.trust)
}

type Preview = NonNullable<AppEventBody['preview']>

function useTracePreview(source?: AttachmentSource, ts?: string) {
  const request = useRef<AbortController | null>(null)
  const [result, setResult] = useState<Preview>()
  const [pending, setPending] = useState(false)
  const [stored, setStored] = useState(false)
  useEffect(() => () => request.current?.abort(), [])

  async function toggle() {
    if (!source || request.current) return
    if (result?.outcome === 'resolved') {
      setStored(!stored)
      return
    }
    const controller = new AbortController()
    request.current = controller
    setPending(true)
    try {
      const event = await privateRequest<AppEventBody>('GET', `/api/private/sites/${source.siteId}/app/events/${encodeURIComponent(source.eventId)}?resolve=proguard`, { signal: controller.signal })
      const preview = event.preview
      if (event.event_id !== source.eventId || (ts && event.ts !== ts) || !preview || (preview.outcome === 'resolved' && !preview.exceptions?.length)) {
        setResult({ outcome: 'unavailable' })
      } else {
        setResult(preview)
      }
    } catch {
      setResult({ outcome: 'unavailable' })
    } finally {
      request.current = null
      setPending(false)
    }
  }

  const t = appsCore.event.preview
  const resolved = result?.outcome === 'resolved'
  const label = resolved ? (stored ? t.showPreview : t.showStored) : t.resolve
  let status = ''
  if (pending) status = t.pending
  else if (resolved) status = stored ? t.stored : t.resolved
  else if (result?.outcome === 'missing') status = t.missing
  else if (result?.outcome === 'timeout') status = t.timeout
  else if (result) status = t.failed
  return { toggle, pending, label, status, exceptions: resolved && !stored ? readBody(result).exceptions : undefined }
}

type BodyProps = { body: unknown; timezone?: string; source?: AttachmentSource; settings?: { org: string; site: string }; ts?: string }

export function EventBodyView(props: BodyProps) {
  return <EventContent key={JSON.stringify([props.source?.siteId, props.source?.eventId, props.ts])} {...props} />
}

function EventContent({ body, timezone = 'UTC', source, settings, ts }: BodyProps) {
  const t = appsCore.event
  const view = readBody(body)
  const eligible = source && canResolve(body, view)
  const preview = useTracePreview(source, ts)
  const exceptions = eligible && preview.exceptions ? preview.exceptions : view.exceptions
  const nothing = !view.message && view.exceptions.length === 0 && view.breadcrumbs.length === 0 && view.contexts.length === 0 && view.tags.length === 0
  return (
    <div className="flex min-w-0 flex-col gap-4">
      {eligible && preview.exceptions ? null : <UnresolvedFramesBanner view={view} settings={settings} />}
      {eligible ? (
        <div className="flex flex-col items-start gap-2 text-sm">
          <Button
            type="button"
            className="h-auto max-w-full whitespace-normal wrap-anywhere"
            aria-disabled={preview.pending}
            onKeyDown={(event) => { if (event.repeat && event.key === 'Enter') event.preventDefault() }}
            onClick={() => void preview.toggle()}
          >
            {preview.label}
          </Button>
          <p>{t.preview.unchanged}</p>
          <p role="status" aria-atomic="true" className="font-medium">{preview.status}</p>
        </div>
      ) : null}
      {view.message ? <Card><CardHeader><CardTitle className="text-base">{t.message}</CardTitle></CardHeader><CardContent><p className="break-words text-sm">{view.message}</p></CardContent></Card> : null}
      {exceptions.map((exception, i) => <ExceptionBlock key={i} exception={exception} index={i} total={exceptions.length} />)}
      {view.breadcrumbs.length > 0 ? (
        <Card>
          <CardHeader><CardTitle className="text-base">{t.breadcrumbs} <InfoTip label={t.aboutBreadcrumbs}>{t.breadcrumbsTip}</InfoTip></CardTitle></CardHeader>
          <CardContent>
            <ol className="flex flex-col text-sm" aria-label={t.breadcrumbs}>
              {view.breadcrumbs.map((crumb, i) => (
                <li key={i} className="flex flex-wrap items-baseline gap-x-3 gap-y-1 py-2">
                  <time className="font-mono text-xs text-muted-foreground">{crumbTime(crumb.timestamp, timezone)}</time>
                  {crumb.level ? <Badge variant={crumb.level === 'error' || crumb.level === 'fatal' ? 'destructive' : 'outline'}>{crumb.level}</Badge> : null}
                  <span className="min-w-0 font-medium wrap-anywhere">{crumb.category || crumb.type || 'default'}</span>
                  {crumb.message ? <span className="min-w-0 break-words text-muted-foreground">{crumb.message}</span> : null}
                  {crumb.data && Object.keys(crumb.data).length > 0 ? <code className="w-full break-all text-xs text-muted-foreground">{show(crumb.data)}</code> : null}
                </li>
              ))}
            </ol>
          </CardContent>
        </Card>
      ) : null}
      {view.contexts.length > 0 || view.request ? (
        <div className="grid gap-4 md:grid-cols-2">
          {view.contexts.map(([name, values]) => <Card key={name}><CardHeader><CardTitle className="text-base capitalize">{name}</CardTitle></CardHeader><CardContent><KeyValues entries={Object.entries(values).filter(([key]) => key !== 'type')} /></CardContent></Card>)}
          {view.request ? <Card><CardHeader><CardTitle className="text-base">{t.request}</CardTitle></CardHeader><CardContent><KeyValues entries={[['method', view.request.method], ['url', view.request.url], ...Object.entries(view.request.headers ?? {})].filter(([, value]) => value) as [string, unknown][]} /></CardContent></Card> : null}
        </div>
      ) : null}
      {view.tags.length > 0 ? (
        <Card>
          <CardHeader><CardTitle className="text-base">{t.tags}</CardTitle></CardHeader>
          <CardContent><ul className="flex flex-wrap gap-2" aria-label={t.tags}>{view.tags.map(([key, value]) => <li key={key} className="flex max-w-full"><Badge variant="outline" className="shrink rounded-xl whitespace-normal wrap-anywhere">{key}: {show(value)}</Badge></li>)}</ul></CardContent>
        </Card>
      ) : null}
      <Attachments attachments={view.attachments} source={source} />
      {view.sdk?.name ? <p className="text-xs text-muted-foreground">{t.sentBy(view.sdk.version ? `${view.sdk.name} ${view.sdk.version}` : view.sdk.name)}</p> : null}
      {nothing ? <p className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">{t.noDetail}</p> : null}
    </div>
  )
}

export function EventDetail({ org, site, siteId, issueId, eventId, timezone }: { org: string; site: string; siteId: number; issueId: number; eventId: string; timezone: string }) {
  const t = appsCore.event
  const event = useAppEvent(siteId, eventId)
  const back = <Link className="text-sm font-medium underline" to="/app/$org/$site/issues/$issue" params={{ org, site, issue: String(issueId) }}>{t.backToIssue}</Link>
  if (event.isPending) return <PageContainer><PageHeader title={t.title} /><p role="status" className="text-sm text-muted-foreground">{t.loading}</p></PageContainer>
  if (event.isError) {
    return (
      <PageContainer><PageHeader title={t.title} />{back}
        {isQueryTimeout(event.error)
          ? <ErrorState level="page" detail={event.error.message} onRetry={() => void event.refetch()} />
          : <p role="alert" className="text-sm text-destructive">{t.unavailable(event.error.message)}</p>}
      </PageContainer>
    )
  }
  return (
    <PageContainer>
      <PageHeader title={t.title} description={<span>{timeInZone(event.data.ts, timezone)} · <span className="font-mono">{event.data.event_id}</span></span>} />
      <OtherZone timeZone={timezone} />
      {back}
      {event.data.trace_id ? (
        <div className="flex flex-wrap gap-4">
          <Link className="text-sm font-medium underline" to="/app/$org/$site/traces/$trace" params={{ org, site, trace: event.data.trace_id }}>{t.viewTrace}</Link>
          <Link className="text-sm font-medium underline" to="/app/$org/$site/obs/logs" params={{ org, site }} search={{ q: `trace:${event.data.trace_id}` }}>{t.viewLogs}</Link>
        </div>
      ) : null}
      <EventBodyView ts={event.data.ts} body={event.data.body} timezone={timezone} source={{ siteId, eventId: event.data.event_id }} settings={{ org, site }} />
    </PageContainer>
  )
}
