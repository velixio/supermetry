import { createContext, useContext, type ComponentType, type SVGProps } from 'react'
import { Link } from '@tanstack/react-router'

import { Button } from '@/components/ui/button'
import { en } from '@/messages/en'
import { ui } from '@/messages/ui'
import { uiFlows } from '@/messages/uiFlows'
import { uiOnboarding } from '@/messages/uiOnboarding'

export const WaitingForEvent = createContext(false)

type EmptyStateProps = {
  /** Legacy card form: "No data for this date range." with an optional tracking link. */
  trackingHref?: string
  /** Page form: say what the page is for and offer one next step. */
  title?: string
  description?: string
  icon?: ComponentType<SVGProps<SVGSVGElement>>
  /** The one primary action: a link when `href` is set, otherwise a button. */
  action?: { label: string; href?: string; onClick?: () => void }
  docsHref?: string
}

export function EmptyState({ trackingHref, title, description, icon: Icon, action, docsHref }: EmptyStateProps) {
  const waiting = useContext(WaitingForEvent)
  if (title) {
    return (
      <section aria-labelledby="empty-state-title" className="flex min-h-36 flex-col items-center justify-center gap-2 rounded-lg bg-card px-4 py-8 text-center">
        {Icon ? <Icon aria-hidden="true" className="size-8 text-muted-foreground" /> : null}
        <h2 id="empty-state-title" className="text-sm font-medium">{title}</h2>
        {description ? <p className="max-w-md min-w-0 wrap-anywhere text-sm text-muted-foreground">{description}</p> : null}
        {action ? (
          action.href ? (
            <Button asChild size="sm" className="h-auto min-h-8 max-w-full whitespace-normal"><Link to={action.href}>{action.label}</Link></Button>
          ) : (
            <Button size="sm" type="button" className="h-auto min-h-8 max-w-full whitespace-normal" onClick={action.onClick}>{action.label}</Button>
          )
        ) : null}
        {docsHref ? (
          <a className="text-sm font-medium text-foreground underline underline-offset-4" href={docsHref} rel="noreferrer" target="_blank">
            {uiOnboarding.empty.docs}
          </a>
        ) : null}
      </section>
    )
  }
  if (waiting) return <p className="flex min-h-36 items-center justify-center px-4 text-center text-sm text-muted-foreground">{uiFlows.install.waitingTitle}</p>
  return (
    <div className="flex min-h-36 flex-col items-center justify-center gap-3 px-4 py-6 text-center">
      <p className="text-sm text-muted-foreground">{en.polish.emptyRange}</p>
      <p className="text-sm text-muted-foreground">{en.polish.emptyNext}</p>
      {trackingHref ? (
        <Button asChild size="sm" variant="secondary">
          <Link to={trackingHref}>{ui.emptyState.setUpTracking}</Link>
        </Button>
      ) : null}
    </div>
  )
}
