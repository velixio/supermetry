import { useLayoutEffect, useRef, useState, type ReactNode, type Ref } from 'react'
import { createPortal } from 'react-dom'

import { en } from '@/messages/en'

import { HeaderToolbar, useHeaderToolbar } from './HeaderToolbar'
import { ResponsiveFilters } from './ResponsiveFilters'

const rowClass = 'sticky top-12 z-10 -my-1 bg-background py-1'
const gap = 8 // px, gap-2

type Props = {
  /** The date. */
  lead: ReactNode
  /** The filters and their chips. */
  children: ReactNode
  /** The controls at the end; they always stay in the header. */
  trailing: ReactNode
  /** The row below the header, while there is one. */
  rowRef: Ref<HTMLDivElement>
}

/**
 * The filters of the dashboard. Wide screens have them in the app header as long as everything fits there. If not,
 * the filters with their chips get a row of their own below it, and if need be the date too, so that nothing is hidden.
 */
export function HeaderFilters({ lead, children, trailing, rowRef }: Props) {
  const { node, active } = useHeaderToolbar()
  if (active && node) return <WideFilters header={node} lead={lead} trailing={trailing} rowRef={rowRef}>{children}</WideFilters>
  return (
    <div ref={rowRef} aria-label={en.polish.filters} className={rowClass} role="group">
      <ResponsiveFilters className="justify-start" lead={lead} trailing={trailing}>{children}</ResponsiveFilters>
    </div>
  )
}

function newHolder() {
  const holder = document.createElement('div')
  holder.className = 'w-max max-w-full shrink-0'
  return holder
}

/** The width without a line break, also where the element is wrapped now. */
function fullWidth(element: HTMLElement) {
  element.style.maxWidth = 'none'
  const width = element.offsetWidth
  element.style.maxWidth = ''
  return width
}

function WideFilters({ header, lead, children, trailing, rowRef }: Props & { header: HTMLElement }) {
  // Each part is drawn into an element that moves between the header and the row, so that open menus, typed text
  // and the element that a dialog gives the focus back to stay the same.
  const [holders] = useState(() => [newHolder(), newHolder()] as const)
  const [inHeader, setInHeader] = useState<0 | 1 | 2>(2)
  const slots = useRef<(HTMLDivElement | null)[]>([])
  const end = useRef<HTMLDivElement>(null)
  const focused = useRef<HTMLElement | null>(null)

  useLayoutEffect(() => {
    holders.forEach((holder, index) => slots.current[index]?.append(holder))
    // An element loses the focus when it moves in the document.
    focused.current?.focus({ preventScroll: true })
    focused.current = null
  }, [holders, inHeader])

  useLayoutEffect(() => {
    const measure = () => {
      const withLead = (end.current?.offsetWidth ?? 0) + gap + fullWidth(holders[0])
      const withFilters = withLead + gap + fullWidth(holders[1])
      const next = withFilters <= header.clientWidth ? 2 : withLead <= header.clientWidth ? 1 : 0
      const current = document.activeElement
      focused.current = current instanceof HTMLElement && holders.some((holder) => holder.contains(current)) ? current : null
      setInHeader(next)
    }
    measure()
    const observer = new ResizeObserver(measure)
    for (const element of [header, ...holders, end.current]) if (element) observer.observe(element)
    return () => observer.disconnect()
  }, [header, holders])

  const slot = (index: number) => <div key={index} ref={(element) => { slots.current[index] = element }} className="contents" />
  return (
    <>
      <HeaderToolbar>
        <div className="flex flex-nowrap items-center justify-end gap-2">
          {[0, 1].filter((index) => index < inHeader).map(slot)}
          <div ref={end} className="flex shrink-0 items-center gap-1" data-testid="filters-trailing">{trailing}</div>
        </div>
      </HeaderToolbar>
      {inHeader < 2 ? (
        <div ref={rowRef} aria-label={en.polish.filters} className={`${rowClass} flex flex-wrap items-center gap-2`} role="group">
          {[0, 1].filter((index) => index >= inHeader).map(slot)}
        </div>
      ) : null}
      {createPortal(lead, holders[0])}
      {createPortal(children, holders[1])}
    </>
  )
}
