import { createContext, useContext, useEffect } from 'react'
import { Link } from '@tanstack/react-router'
import { CompassIcon, TriangleAlertIcon } from 'lucide-react'

import { SupportLink } from '@/components/SupportLink'
import { Button } from '@/components/ui/button'
import { uiFlows } from '@/messages/uiFlows'

/** True inside the app shell, which already provides the page's main landmark. */
export const InAppShell = createContext(false)

/** The router's not-found and error fallbacks; outside the shell it brings its own main landmark. */
function StandalonePage({ icon, title, body, children }: { icon: React.ReactNode; title: string; body: string; children: React.ReactNode }) {
  const inShell = useContext(InAppShell)
  const Wrapper = inShell ? 'div' : 'main'
  return (
    <Wrapper {...(inShell ? {} : { id: 'main-content', tabIndex: -1 })} className={inShell ? 'grid place-items-center px-5 py-12' : 'grid min-h-dvh place-items-center bg-background px-5 py-12 text-foreground'}>
      <section className="flex w-full max-w-md flex-col items-start gap-4">
        <span aria-hidden="true" className="grid size-10 place-items-center rounded-full bg-muted text-muted-foreground">{icon}</span>
        <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
        <p className="text-sm text-muted-foreground">{body}</p>
        <div className="flex flex-wrap gap-2">{children}</div>
        <SupportLink />
      </section>
    </Wrapper>
  )
}

export function NotFoundPage() {
  return (
    <StandalonePage icon={<CompassIcon className="size-5" />} title={uiFlows.errors.notFoundTitle} body={uiFlows.errors.notFoundBody}>
      <Button asChild><Link to="/app">{uiFlows.errors.goHome}</Link></Button>
    </StandalonePage>
  )
}

/** The root error fallback. The raw error stays in the console; the page explains what to do next. */
export function RouteErrorPage({ error, reset }: { error: unknown; reset?: () => void }) {
  useEffect(() => {
    console.error(error)
  }, [error])
  return (
    <StandalonePage icon={<TriangleAlertIcon className="size-5" />} title={uiFlows.errors.errorTitle} body={uiFlows.errors.errorBody}>
      {reset ? <Button type="button" onClick={reset}>{uiFlows.common.retry}</Button> : null}
      {/* A full load leaves a broken client state behind. */}
      <Button asChild variant="outline"><a href="/app">{uiFlows.errors.goHome}</a></Button>
    </StandalonePage>
  )
}
