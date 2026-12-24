import type { ReactNode, Ref } from 'react'

import { en } from '@/messages/en'

import { HeaderToolbar, useHeaderToolbar } from './HeaderToolbar'
import { ResponsiveFilters } from './ResponsiveFilters'

const rowClass = 'sticky top-12 z-10 -my-1 bg-background py-1'

/** The dashboard switcher has one width, so that nothing moves when its code and the name of the dashboard arrive. */
export const switcherWidth = 'w-10 sm:w-48 @max-[40rem]/filters:w-9'

type Props = {
  /** The date. */
  lead: ReactNode
  /** The buttons that choose filters. */
  controls: ReactNode
  /** The active filters, or null without any. */
  chips: ReactNode
  /** The controls at the end. */
  trailing: ReactNode
  /** The sticky row, while there is one. */
  rowRef: Ref<HTMLDivElement>
}

/**
 * The filters of the dashboard. Wide screens have the controls in the app header; its container `filters` tells them
 * when to become icons (below 55rem) and to shorten the date and the switcher (below 40rem); a date that is still too
 * long is cut off. Active filters always have a row of their own. All of this follows from the address and from CSS,
 * so nothing moves while the page loads.
 */
export function HeaderFilters({ lead, controls, chips, trailing, rowRef }: Props) {
  const { active } = useHeaderToolbar()
  if (active) {
    return (
      <>
        <HeaderToolbar>
          <div className="@container/filters w-full">
            {/* An auto margin, not justify-end: what does not fit can then still be scrolled to. */}
            <div className="flex items-center gap-2 [&>:first-child]:ms-auto">
              <div className="min-w-0">{lead}</div>
              {controls}
              <div className="flex shrink-0 items-center gap-1" data-testid="filters-trailing">{trailing}</div>
            </div>
          </div>
        </HeaderToolbar>
        {chips ? <div ref={rowRef} aria-label={en.polish.filters} className={rowClass} data-testid="filter-chips" role="group">{chips}</div> : null}
      </>
    )
  }
  return (
    <>
      <div ref={rowRef} aria-label={en.polish.filters} className={rowClass} role="group">
        <ResponsiveFilters className="justify-start" lead={lead} trailing={trailing}>{controls}</ResponsiveFilters>
      </div>
      {/* Not sticky: on a phone a few filters would cover much of the page. */}
      {chips ? <div data-testid="filter-chips">{chips}</div> : null}
    </>
  )
}
