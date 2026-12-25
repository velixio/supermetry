import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { LoaderCircleIcon } from 'lucide-react'

import { shell } from '@/messages/shell'

/** The question usually takes less than this, and is then not worth telling. */
const quietMs = 600
/** Menus and dialogs close at an Escape, a press or a focus outside of them. The page underneath must stay as it is. */
const hidden = ['keydown', 'keyup', 'pointerdown', 'pointerup', 'mousedown', 'mouseup', 'touchstart', 'touchend', 'click', 'focusin', 'focusout'] as const

/**
 * Covers the page, with its dialogs and messages, while it asks who signed in. The page stays underneath with
 * everything typed in it, but can be neither seen, read out nor used, and gets the focus back afterwards.
 */
export function SessionCover() {
  const cover = useRef<HTMLDivElement>(null)
  const [slow, setSlow] = useState(false)
  useEffect(() => {
    const timer = setTimeout(() => setSlow(true), quietMs)
    return () => clearTimeout(timer)
  }, [])
  useLayoutEffect(() => {
    const focused = document.activeElement
    const covered: Element[] = []
    const add = (node: Node) => {
      if (!(node instanceof Element) || node === cover.current || node.hasAttribute('inert')) return
      node.setAttribute('inert', '')
      covered.push(node)
    }
    // Not the events of the window itself, such as its focus.
    const stop = (event: Event) => { if (event.target !== window) event.stopImmediatePropagation() }
    hidden.forEach((type) => window.addEventListener(type, stop, true))
    if (focused instanceof HTMLElement && focused !== document.body) focused.blur()
    Array.from(document.body.children).forEach(add)
    const watch = new MutationObserver((changes) => changes.forEach((change) => change.addedNodes.forEach(add)))
    watch.observe(document.body, { childList: true })
    return () => {
      watch.disconnect()
      covered.forEach((node) => node.removeAttribute('inert'))
      if (focused instanceof HTMLElement && document.activeElement === document.body) focused.focus({ preventScroll: true })
      hidden.forEach((type) => window.removeEventListener(type, stop, true))
    }
  }, [])
  return createPortal(
    // An open dialog turns the pointer off for the page.
    <div ref={cover} data-slot="session-cover" className="pointer-events-auto fixed inset-0 z-[2147483647] grid place-items-center bg-background px-5 text-foreground">
      <p role="status" className="flex items-center gap-2 text-sm text-muted-foreground">
        {slow ? <><LoaderCircleIcon aria-hidden="true" className="size-4 animate-spin" />{shell.session.checking}</> : null}
      </p>
    </div>,
    document.body,
  )
}
