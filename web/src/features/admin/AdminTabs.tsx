import { useLayoutEffect, useRef, type FocusEvent } from 'react'
import { Link, useRouter } from '@tanstack/react-router'

import { mainAdmin } from '@/messages/mainAdmin'

const sections = [
  ['/app/admin/users', mainAdmin.users],
  ['/app/admin/organizations', mainAdmin.organizations],
  ['/app/admin/sites', mainAdmin.sites],
  ['/app/admin/settings', mainAdmin.settings],
  ['/app/admin/email', mainAdmin.email],
  ['/app/admin/security', mainAdmin.security],
  ['/app/admin/audit', mainAdmin.audit],
  ['/app/admin/system', mainAdmin.system],
  ['/app/admin/update', mainAdmin.update],
] as const

/**
 * The areas of the administration, in one line that scrolls sideways. It must not wrap: in some languages it needs a
 * second line only once the web font is there, and then the whole page moves. For the same reason its height is fixed
 * and has room for a scrollbar, which the margins take back.
 */
export function AdminTabs() {
  const row = useRef<HTMLElement>(null)
  const router = useRouter()
  useLayoutEffect(() => {
    const nav = row.current
    if (!nav) return
    // Brings the current area into sight, with its neighbours. Only the row scrolls, never the page.
    const showCurrent = () => {
      const box = nav.getBoundingClientRect()
      const current = nav.querySelector('[aria-current=page]')?.getBoundingClientRect()
      if (current) nav.scrollBy?.({ left: current.left + current.width / 2 - box.left - box.width / 2, behavior: 'instant' })
      fadeEdges(nav)
    }
    showCurrent()
    // On every new page and after Back, when the router has put the row back to where it was.
    const stop = router.subscribe('onRendered', showCurrent)
    // The web font, larger text and a turned phone change the widths. The keyboard focus stays in sight then.
    const sizes = new ResizeObserver(() => {
      const focused = nav.querySelector(':focus-visible')
      if (focused) showLink(nav, focused)
      else showCurrent()
      fadeEdges(nav)
    })
    for (const element of [nav, ...nav.children]) sizes.observe(element)
    return () => { stop(); sizes.disconnect() }
  }, [router])
  // A browser leaves a link that is partly in sight where it is. Not for a mouse: the link would move away under the click.
  const showFocused = (event: FocusEvent<HTMLElement>) => {
    if (event.target.matches(':focus-visible')) showLink(event.currentTarget, event.target)
  }
  return (
    <nav ref={row} onFocus={showFocused} onScroll={(event) => fadeEdges(event.currentTarget)} aria-label={mainAdmin.nav} className="scroll-px-11 -m-1 -mb-4 flex h-10 items-start gap-1 overflow-x-auto overflow-y-hidden p-1 [mask-image:linear-gradient(to_right,transparent,#000_var(--more-left,0px),#000_calc(100%-var(--more-right,0px)),transparent)] [scrollbar-width:thin] max-sm:h-16">
      {sections.map(([to, label]) => (
        <Link key={to} to={to} className="inline-flex shrink-0 max-sm:min-h-11 items-center rounded-md px-3 text-sm whitespace-nowrap hover:bg-muted" activeProps={{ className: 'bg-muted font-medium', 'aria-current': 'page' }}>{label}</Link>
      ))}
    </nav>
  )
}

/** Scrolls the row, and never the page, just far enough that the link is clear of both edges. */
function showLink(nav: HTMLElement, link: Element) {
  const [box, own] = [nav.getBoundingClientRect(), link.getBoundingClientRect()]
  const room = parseFloat(getComputedStyle(nav).scrollPaddingLeft) || 0
  const left = Math.min(own.left - box.left - room, 0) || Math.max(own.right - box.right + room, 0)
  if (left) nav.scrollBy?.({ left, behavior: 'instant' })
}

/**
 * Fades the row where it goes on, unless only the empty edge of a tab (px-3) is hidden there.
 * The fade is narrower than its scroll padding, so a focused link is never under it.
 */
function fadeEdges(nav: HTMLElement) {
  const hidden = nav.scrollWidth - nav.clientWidth
  // Right to left the position counts from 0 down.
  const left = getComputedStyle(nav).direction === 'rtl' ? hidden + nav.scrollLeft : nav.scrollLeft
  nav.style.setProperty('--more-left', left > 12 ? '2.5rem' : '0px')
  nav.style.setProperty('--more-right', hidden - left > 12 ? '2.5rem' : '0px')
}
