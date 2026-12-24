import { useEffect, useState } from 'react'

import { Button } from '@/components/ui/button'
import { useCopyStatus } from '@/features/settings/InstallRecipes'
import { appsMoreSetup as t } from '@/messages/appsMoreSetup'
import { uiFlows } from '@/messages/uiFlows'

import { useAppOverview } from './api'

const POLL_MS = 5000
const GIVE_UP_MS = 120_000

/** One `kind: "error"` report, ready to paste into a terminal; the key stays a placeholder. */
export function testReportSnippet(origin: string, appId: string): string {
  const body = JSON.stringify({ site: appId, events: [{ id: 'setup-check-1', kind: 'error', release: '0.0.0-test', platform: 'other', error_type: 'SetupCheck', frames: 'setup check' }] })
  return `curl --request POST ${origin}/api/public/v1/app-events \\\n  --header 'Content-Type: application/json' \\\n  --header 'X-Supermetry-Key: <your key>' \\\n  --data '${body}'`
}

/** 32 hex digits. Not `crypto.randomUUID`, which a page without HTTPS does not have. */
const newEventId = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, '0')).join('')

/**
 * One test error over the DSN, as a Sentry SDK would send it: ready to run, since a DSN key can only send. It names its own
 * user agent, because the crawler filter, which is on by default, drops events from curl. The ID is new for each command: the
 * server drops a second event with the same one.
 */
export function testErrorSnippet(dsn: string, eventId = newEventId()): string {
  const url = new URL(dsn)
  const at = url.pathname.lastIndexOf('/')
  const body = JSON.stringify({ event_id: eventId, level: 'error', platform: 'other', release: '0.0.0-test', exception: { values: [{ type: 'SetupCheck', value: 'Test error from the setup page' }] } })
  return `curl --request POST '${url.origin}${url.pathname.slice(0, at)}/api${url.pathname.slice(at)}/store/?sentry_version=7&sentry_key=${url.username}' \\\n  --user-agent 'supermetry-setup/1' \\\n  --header 'Content-Type: application/json' \\\n  --data '${body}'`
}

/** Three-step setup checklist; the last step polls the overview until the first report arrives. With a DSN it uses that, otherwise the ingest key. */
export function TestReportCheck({ appId, siteId, timezone, dsn, origin = window.location.origin }: { appId: string; siteId: number; timezone: string; dsn?: string; origin?: string }) {
  const { copied, copy } = useCopyStatus()
  const [attempt, setAttempt] = useState(0)
  const [timedOut, setTimedOut] = useState(false)
  const [received, setReceived] = useState(false)
  const active = !received && !timedOut
  const overview = useAppOverview(siteId, { period: '7d' }, timezone, { refetchInterval: active ? POLL_MS : false })
  const events = overview.data?.events ?? 0
  useEffect(() => { if (events > 0) setReceived(true) }, [events])
  useEffect(() => {
    if (received) return undefined
    const timer = setTimeout(() => setTimedOut(true), GIVE_UP_MS)
    return () => clearTimeout(timer)
  }, [received, attempt])
  const [eventId, setEventId] = useState(newEventId)
  const snippet = dsn ? testErrorSnippet(dsn, eventId) : testReportSnippet(origin, appId)
  const add = dsn ? t.testReport.addDsn : t.testReport.addKey
  const state = received ? 'received' : timedOut ? 'timed-out' : 'waiting'
  return (
    <ol className="flex flex-col gap-3 text-sm" aria-label={t.testReport.steps}>
      <li><strong>{add.title}</strong> {add.body}</li>
      <li className="flex flex-col gap-2">
        <span><strong>{t.testReport.send.title}</strong> {dsn ? t.testReport.sendDsn : t.testReport.send.body}</span>
        <pre dir="ltr" className="whitespace-pre-wrap break-all rounded-lg bg-muted p-3 text-xs"><code>{snippet}</code></pre>
        <div className="flex flex-wrap items-center gap-3">
          <Button type="button" size="sm" variant="outline" onClick={() => { void copy(snippet); setEventId(newEventId()) }}>{t.testReport.copyCommand}</Button>
          {copied ? <span role="status" className="text-muted-foreground">{copied === 'yes' ? uiFlows.common.copied : uiFlows.common.copyManual}</span> : null}
        </div>
      </li>
      <li className="flex flex-wrap items-center gap-2">
        <strong>{t.testReport.check.title}</strong>
        <span role="status" data-state={state} className={received ? 'font-medium text-chart-2' : 'text-muted-foreground'}>
          {received ? t.testReport.received : timedOut ? t.testReport.timedOut : t.testReport.waiting}
        </span>
        {timedOut ? <Button type="button" size="sm" variant="outline" onClick={() => { setTimedOut(false); setAttempt(attempt + 1) }}>{t.testReport.checkAgain}</Button> : null}
      </li>
    </ol>
  )
}
