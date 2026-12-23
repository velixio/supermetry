import { useEffect, useRef, useState, type RefObject } from 'react'

/*
 * Where the focus goes when a dialog, alert dialog or sheet closes. The parts in components/ui use this for every
 * dialog, so a dialog needs no code of its own unless the focus must go somewhere new.
 */

/** Also a country on the map. */
type Focusable = HTMLElement | SVGElement
const isFocusable = (value: unknown): value is Focusable => value instanceof HTMLElement || value instanceof SVGElement

const control = 'a[href],button,input,select,textarea,summary,[tabindex],[role^=menuitem]'
const layer = '[role=dialog],[role=alertdialog],[role=menu],[role=listbox]'

/** For each open layer, the places to return to from it, best first. */
const origins = new WeakMap<Element, Focusable[]>()
/**
 * The control used last. The browser's active element is not enough: Safari does not focus a clicked button, and a
 * button that is disabled while its request runs loses the focus before the dialog opens.
 */
let lastUsed: Focusable | null = null

/** The element, then the layer it is in, then the places to return to from that layer. */
function returnPoints(element: Focusable): Focusable[] {
  const around = element.closest<HTMLElement>(layer)
  return around ? [element, around, ...(origins.get(around) ?? [])] : [element]
}

function used(element: Focusable | null) {
  lastUsed = element
  const around = element?.closest(layer)
  if (!around?.id || origins.has(around)) return
  // A menu or popover: its button is known only while it is open, and an item is gone once the dialog it opened shows.
  const button = document.querySelector<HTMLElement>(`[aria-controls="${around.id}"]`)
  if (button) origins.set(around, returnPoints(button))
}

if (typeof document !== 'undefined') {
  document.addEventListener('focusin', (event) => {
    const element = event.target
    // A box that takes the focus because the control inside it lost it says nothing new.
    if (isFocusable(element) && !(lastUsed && element.contains(lastUsed))) used(element)
  }, true)
  document.addEventListener('click', (event) => {
    if (!(event.target instanceof Element)) return
    const element = event.target.closest<Focusable>(control)
    // Enter in a field also clicks the form's button; the reader is still in the field.
    if (element instanceof HTMLButtonElement && element.form && document.activeElement instanceof HTMLInputElement && document.activeElement.form === element.form) return
    used(element)
  }, true)
}

function currentPoints(): Focusable[] {
  const active = document.activeElement
  const element = lastUsed ?? (isFocusable(active) && active !== document.body ? active : null)
  return element ? returnPoints(element) : []
}

function takesFocus(element: Focusable): boolean {
  if (element.closest(layer)?.getAttribute('data-state') === 'closed') return false
  // The page stands where the reader left it.
  element.focus({ preventScroll: true })
  return document.activeElement === element
}

const pageTitle = () => ['main h1', 'h1', 'main :is(h2,h3)'].map((place) => document.querySelector<HTMLElement>(place)).find(Boolean)

/**
 * Moves the focus to the title of the page, or its first heading, for a control that is gone after its action. The page
 * does not scroll: the reader stays at the row they worked on, and the next Tab brings its control into view anyway.
 */
export function focusPageTitle(): void {
  const title = pageTitle() ?? document.querySelector<HTMLElement>('main')
  if (!title) return
  title.tabIndex = -1
  title.focus({ preventScroll: true })
  // The same action often leads to another page, which takes this title away a moment later.
  const area = title.closest('main')
  const watch = new MutationObserver(() => {
    if (title.isConnected) return
    if (!area?.isConnected) return stop()
    const lost = !document.activeElement || document.activeElement === document.body
    if (lost && !pageTitle()) return
    stop()
    if (lost) focusPageTitle()
  })
  const timer = setTimeout(() => stop(), 5_000)
  const stop = () => { watch.disconnect(); clearTimeout(timer) }
  watch.observe(document.body, { childList: true, subtree: true })
}

function returnFocus(points: Focusable[], again = false): void {
  const active = document.activeElement
  // Someone else has placed the focus already, such as a new page or a dialog that follows this one.
  if (active && active !== document.body && !(points[0] && active.contains(points[0]))) return
  // The end of a request closes the dialog and enables the button again, not always in this order.
  if (!again && points[0]?.matches(':disabled')) {
    setTimeout(() => returnFocus(points, true), 50)
    return
  }
  if (points.some(takesFocus)) return
  focusPageTitle()
}

type Memory = { content: RefObject<HTMLDivElement | null>; points: RefObject<Focusable[]> }

/**
 * For the content of a dialog: the focus returns to the control used before it opened. If that is gone or disabled, it
 * goes to the dialog below that is still open, then to the title of the page. A caller's `onCloseAutoFocus` comes
 * first, and with `preventDefault` it decides alone.
 */
export function useReturnFocus(onCloseAutoFocus?: (event: Event) => void) {
  const content = useRef<HTMLDivElement>(null)
  const points = useRef<Focusable[]>([])
  return {
    memory: { content, points } satisfies Memory,
    onCloseAutoFocus: (event: Event) => {
      onCloseAutoFocus?.(event)
      if (event.defaultPrevented) return
      event.preventDefault()
      returnFocus(points.current)
    },
  }
}

/** Goes inside the content: it is mounted as the dialog opens, and reads the focus before a field with autoFocus takes it. */
export function RememberFocus({ content, points }: Memory) {
  const [found] = useState(currentPoints)
  useEffect(() => {
    points.current = found
    if (content.current) origins.set(content.current, found)
  }, [content, points, found])
  return null
}

/** For `onCloseAutoFocus`: the focus goes to the target instead of returning, if the target is there. */
export function focusInstead(event: Event, target: HTMLElement | null | undefined): void {
  target?.focus()
  if (target && document.activeElement === target) event.preventDefault()
}
