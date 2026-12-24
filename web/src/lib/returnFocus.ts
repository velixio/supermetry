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

const title = () => document.querySelector<HTMLElement>('main h1') ?? document.querySelector<HTMLElement>('h1')
const anyHeading = () => title() ?? document.querySelector<HTMLElement>('main :is(h2,h3)') ?? document.querySelector<HTMLElement>('main')
/** Does nothing when the page itself is gone by then, as at the end of a unit test. */
const wait = (run: () => void, ms: number) => setTimeout(() => { if (typeof document !== 'undefined') run() }, ms)
const lost = () => !document.activeElement || document.activeElement === document.body

/**
 * A title that only repeats the breadcrumb is hidden, and another may be scrolled away. While it has the focus, its text
 * and the ring show in the header, over the breadcrumb, so that nothing on the page moves or is covered.
 */
function showFocusedTitle(heading: HTMLElement) {
  const main = heading.closest('main')
  if (!main || !heading.matches(':focus-visible')) return
  const header = document.querySelector('header:not(main *)')?.getBoundingClientRect()
  const top = header?.bottom ?? 0
  const inView = () => {
    const box = heading.getBoundingClientRect()
    return box.width > 1 && box.height > 1 && box.top >= top && box.bottom <= innerHeight
  }
  if (inView()) return
  const area = main.getBoundingClientRect()
  const label = document.createElement('div')
  label.setAttribute('aria-hidden', 'true')
  label.dataset.slot = 'focused-title'
  label.className = 'pointer-events-none fixed z-30 flex items-center ps-11 pe-3'
  Object.assign(label.style, { top: `${header?.top ?? 0}px`, height: `${header?.height ?? 48}px`, left: `${area.left}px`, width: `${area.width}px` })
  const text = document.createElement('span')
  text.className = 'truncate rounded-md bg-background px-2 py-1 text-base font-semibold text-foreground outline-2 outline-ring outline-solid'
  text.textContent = heading.textContent
  label.append(text)
  document.body.append(label)
  const update = () => { if (document.activeElement !== heading || inView()) remove() }
  const watch = new MutationObserver(update)
  const remove = () => {
    label.remove()
    watch.disconnect()
    heading.removeEventListener('blur', remove)
    removeEventListener('scroll', update, true)
    removeEventListener('resize', remove)
  }
  heading.addEventListener('blur', remove)
  addEventListener('scroll', update, true)
  addEventListener('resize', remove)
  watch.observe(document.body, { childList: true, subtree: true })
}

/** Has the focus only because the page had no title yet. */
let substitute: HTMLElement | null = null

function placeOnTitle(heading = anyHeading()) {
  if (!heading) return
  substitute = heading.tagName === 'H1' ? null : heading
  heading.tabIndex = -1
  heading.focus({ preventScroll: true })
  if (heading.tagName !== 'MAIN') showFocusedTitle(heading)
}

/** The end of a request may remove the control that has the focus, or its page, a while after the dialog has closed. */
const KEEP_MS = 10_000
/** How long a page may load without a title before its first heading has to do. */
const TITLE_MS = 1_500
let stopKeeping = () => {}

/**
 * For a while the focus is not left on the page body: it goes back to the points, or to the title of the page that is
 * there by then. It never moves a focus that is somewhere else, also in the controls of the browser. A press with the mouse
 * or a finger ends it, and so does Tab past the last control or before the first one.
 */
export function keepFocus(points: Focusable[] = [], nearTakesFocus: () => boolean = () => false) {
  stopKeeping()
  const end = Date.now() + KEEP_MS
  let since = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  const later = () => { timer ??= wait(check, 100) }
  const check = () => {
    timer = undefined
    // In the controls of the browser or in another window. The check runs again when the person comes back.
    if (!document.hasFocus()) return
    const over = Date.now() >= end
    if (substitute && document.activeElement === substitute && title()) placeOnTitle()
    if (!lost() || document.querySelector(`:is(${layer})[data-state=open]`)) {
      since = 0
      return over ? stop() : undefined
    }
    // A dialog that is just closing places the focus itself a moment later.
    if (!since) {
      since = Date.now()
      return later()
    }
    // Disabled while its request runs.
    const waiting = points.some((point) => point.isConnected && point.matches(':disabled'))
    if (!points.some(takesFocus) && !nearTakesFocus()) {
      const heading = title() ?? (over || Date.now() - since >= TITLE_MS ? anyHeading() : null)
      if (heading && (!waiting || over)) placeOnTitle(heading)
    }
    if (over) stop()
    else if (lost()) later()
    else since = 0
  }
  // The check runs only now and then: without this, two short losses, such as two dialogs that close, would be one long one.
  const found = () => { since = 0 }
  const watch = new MutationObserver(later)
  const last = wait(() => check(), KEEP_MS)
  const onKey = (event: KeyboardEvent) => { if (event.key === 'Tab') wait(() => { if (lost()) stop() }, 0) }
  const stop = () => {
    watch.disconnect()
    clearTimeout(timer)
    clearTimeout(last)
    document.removeEventListener('focusin', found, true)
    document.removeEventListener('pointerdown', stop, true)
    document.removeEventListener('keydown', onKey, true)
    removeEventListener('focus', later)
  }
  stopKeeping = stop
  document.addEventListener('focusin', found, true)
  document.addEventListener('pointerdown', stop, true)
  document.addEventListener('keydown', onKey, true)
  addEventListener('focus', later)
  watch.observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ['disabled'] })
  later()
}

const cards = 'section,article,aside,[data-slot=card]'

/**
 * As keepFocus, for a control that goes away inside a card: the focus goes to the heading of that card, or to the card
 * if it has only a name, so that the reader does not lose their place on a long page. Call it while the control is still there.
 */
export function keepFocusInCard(control: Element) {
  const around: HTMLElement[] = []
  for (let card = control.closest<HTMLElement>(cards); card; card = card.parentElement?.closest<HTMLElement>(cards) ?? null) around.push(card)
  // Looked up each time: the card may draw its heading anew when its data arrives.
  keepFocus([], () => {
    for (const card of around) {
      if (!card.isConnected) continue
      // A section around the whole page is no card: its title is the place then.
      if (card.querySelector('h1')) return false
      // Not the heading of another card inside this one.
      const heading = [...card.querySelectorAll<HTMLElement>('h2,h3,h4,h5,h6')].find((item) => item.closest(cards) === card)
      const place = heading ?? (card.matches('[aria-label],[aria-labelledby]') ? card : null)
      if (!place) continue
      const added = !place.hasAttribute('tabindex')
      if (added) place.tabIndex = -1
      if (takesFocus(place)) {
        if (heading) showFocusedTitle(heading)
        // Otherwise a later click on any text of the card would focus all of it.
        else if (added) {
          const left = () => {
            // Only the window has lost the focus: the card has it again when the person comes back.
            if (document.activeElement === card) return
            card.removeEventListener('blur', left)
            card.removeAttribute('tabindex')
          }
          card.addEventListener('blur', left)
        }
        return true
      }
      if (added) place.removeAttribute('tabindex')
    }
    return false
  })
}

/**
 * Moves the focus to the title of the page, or its first heading, for a control that is gone after its action. The page
 * does not scroll: the reader stays at the row they worked on, and the next Tab brings its control into view anyway.
 */
export function focusPageTitle(): void {
  placeOnTitle()
  keepFocus()
}

let page: string | undefined
let interacted = false
let presses = 0
const TITLE_AFTER_LOAD = 'sm.focus-title'
if (typeof document !== 'undefined') {
  for (const type of ['pointerdown', 'keydown']) document.addEventListener(type, () => { interacted = true }, true)
  document.addEventListener('pointerdown', () => { presses++ }, true)
}

/** After a change of page: the new title gets the focus if the control used is gone with the old page. Not on the first load. */
export function pageChanged(path: string): void {
  const first = page === undefined
  if (page === path) return
  page = path
  let asked = false
  // A browser can refuse the storage; the title then does not get the focus.
  try {
    asked = first && sessionStorage.getItem(TITLE_AFTER_LOAD) !== null
    if (asked) sessionStorage.removeItem(TITLE_AFTER_LOAD)
  } catch { /* as above */ }
  if (asked || (!first && interacted)) keepFocus()
}

/** Loads a page anew, as the answer to an action in a dialog: there the title gets the focus too. */
export function loadPage(url: string): void {
  try { sessionStorage.setItem(TITLE_AFTER_LOAD, '1') } catch { /* as in pageChanged */ }
  window.location.assign(url)
}

/** How often, 50 ms apart, to look whether the control is enabled again. Counted, so that a page that hangs meanwhile does not use up the time. */
const ENABLED_TRIES = 12

function returnFocus(points: Focusable[], tries = ENABLED_TRIES, pressesBefore = presses): void {
  // A press with the mouse or a finger during the wait has put the focus where the person wants it.
  if (presses !== pressesBefore) return
  if (!document.hasFocus()) return keepFocus(points)
  const active = document.activeElement
  // Someone else has placed the focus already, such as a new page or a dialog that follows this one.
  if (active && active !== document.body && !(points[0] && active.contains(points[0]))) return keepFocus()
  // The end of a request closes the dialog and enables the button again, not always in this order, and on a slow
  // device with a while between them.
  if (tries > 0 && points[0]?.matches(':disabled')) {
    wait(() => returnFocus(points, tries - 1, pressesBefore), 50)
    return
  }
  if (!points.some(takesFocus)) placeOnTitle()
  keepFocus(points)
}

type Memory = { content: RefObject<HTMLDivElement | null>; points: RefObject<Focusable[]> }

/**
 * For the content of a dialog: the focus returns to the control used before it opened. If that is gone or disabled, it
 * goes to the dialog below that is still open, then to the title of the page, also if it goes only later. A caller's `onCloseAutoFocus` comes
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

/**
 * A button that is disabled while its request runs loses the focus. The dialog holds it meanwhile, so that Escape and Tab
 * work, and gives it back when the request has failed.
 */
function keepFocusInside(content: HTMLElement) {
  let button: Focusable | null = null
  let timer: ReturnType<typeof setTimeout> | undefined
  const check = () => {
    timer = undefined
    const active = document.activeElement
    if (content.getAttribute('data-state') === 'closed') return
    if (button && !button.matches(':disabled')) {
      if (button.isConnected && (lost() || active === content)) button.focus()
      button = null
    } else if (!button && (lost() || active?.matches(':disabled')) && lastUsed?.matches(':disabled') && content.contains(lastUsed)) {
      button = lastUsed
      content.focus({ preventScroll: true })
    }
  }
  const watch = new MutationObserver(() => { timer ??= wait(check, 30) })
  watch.observe(content, { subtree: true, attributes: true, attributeFilter: ['disabled'] })
  return () => { watch.disconnect(); clearTimeout(timer) }
}

/** Goes inside the content: it is mounted as the dialog opens, and reads the focus before a field with autoFocus takes it. */
export function RememberFocus({ content, points }: Memory) {
  const [found] = useState(currentPoints)
  useEffect(() => {
    points.current = found
    if (!content.current) return
    origins.set(content.current, found)
    return keepFocusInside(content.current)
  }, [content, points, found])
  return null
}

/** For `onCloseAutoFocus`: the focus goes to the target instead of returning, if the target is there. */
export function focusInstead(event: Event, target: HTMLElement | null | undefined): void {
  target?.focus()
  if (target && document.activeElement === target) event.preventDefault()
}
