import { useState, type ReactNode } from 'react'

import { ErrorState } from '@/components/ErrorState'
import { Button } from '@/components/ui/button'
import { isQueryTimeout } from '@/lib/apiProblem'
import { appsCore } from '@/messages/appsCore'
import { appsMoreIssues } from '@/messages/appsMoreIssues'

import { Frame, UnresolvedFramesBanner, useAppEvent } from './EventDetail'
import { readBody, type BodyException } from './eventBody'

/** Frames shown when none of them is marked as the app's own. */
const TOP_FRAMES = 5

function ExceptionStack({ exception }: { exception: BodyException }) {
  const t = appsCore.event.exception
  const [all, setAll] = useState(false)
  const frames = [...(exception.frames ?? [])].reverse() // Stored oldest call first; show the crash site on top.
  const own = frames.filter((frame) => frame.in_app === true)
  const few = own.length > 0 ? own : frames.slice(0, TOP_FRAMES)
  return (
    <section className="flex flex-col gap-2">
      <p className="break-words text-sm"><span className="font-medium">{exception.type || t.fallbackType}</span>{exception.value ? `: ${exception.value}` : ''}</p>
      {frames.length === 0
        ? <p className="text-xs text-muted-foreground">{t.noFrames}</p>
        : <ul className="flex flex-col gap-1" aria-label={exception.type ? t.framesFor(exception.type) : t.framesForUntyped}>{(all ? frames : few).map((frame, i) => <Frame key={i} frame={frame} />)}</ul>}
      {few.length < frames.length ? (
        <div><Button type="button" size="sm" variant="ghost" aria-expanded={all} onClick={() => setAll(!all)}>{all ? appsMoreIssues.events.appFrames : appsMoreIssues.events.allFrames(frames.length)}</Button></div>
      ) : null}
    </section>
  )
}

/**
 * The stack trace of one event with the source lines its stored body carries, from uploaded source maps or from the
 * SDK. Shows the fallback when the event has no body, but not when loading it took too long: bodies are kept for 30 days, and native events have none.
 */
export function EventStack({ siteId, eventId, org, site, fallback }: { siteId: number; eventId: string; org: string; site: string; fallback: ReactNode }) {
  const event = useAppEvent(siteId, eventId, { retry: false })
  if (event.isPending) return <p role="status" className="text-xs text-muted-foreground">{appsMoreIssues.events.loadingStack}</p>
  if (isQueryTimeout(event.error)) return <ErrorState detail={event.error?.message} onRetry={() => void event.refetch()} />
  const view = readBody(event.data?.body)
  if (view.exceptions.every((exception) => (exception.frames ?? []).length === 0)) return fallback
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <UnresolvedFramesBanner view={view} settings={{ org, site }} />
      {view.exceptions.map((exception, i) => <ExceptionStack key={i} exception={exception} />)}
    </div>
  )
}
