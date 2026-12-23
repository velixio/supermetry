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

/** Three-step setup checklist; the last step polls the overview until the first report arrives. */
export function TestReportCheck({ appId, siteId, timezone, origin = window.location.origin }: { appId: string; siteId: number; timezone: string; origin?: string }) {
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
  const snippet = testReportSnippet(origin, appId)
  const state = received ? 'received' : timedOut ? 'timed-out' : 'waiting'
  return (
    <ol className="flex flex-col gap-3 text-sm" aria-label={t.testReport.steps}>
      <li><strong>{t.testReport.addKey.title}</strong> {t.testReport.addKey.body}</li>
      <li className="flex flex-col gap-2">
        <span><strong>{t.testReport.send.title}</strong> {t.testReport.send.body}</span>
        <pre dir="ltr" className="whitespace-pre-wrap break-all rounded-lg bg-muted p-3 text-xs"><code>{snippet}</code></pre>
        <div className="flex flex-wrap items-center gap-3">
          <Button type="button" size="sm" variant="outline" onClick={() => void copy(snippet)}>{t.testReport.copyCommand}</Button>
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
