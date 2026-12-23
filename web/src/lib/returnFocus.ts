/** Moves the focus to the title of the page, for a control that is gone after its action. */
export function focusPageTitle(): void {
  const title = document.querySelector<HTMLElement>('main h1, h1')
  if (!title) return
  title.tabIndex = -1
  title.focus()
}

/**
 * For `onCloseAutoFocus` of a dialog without a trigger of its own: without this the focus ends on the page's body.
 * The first target that takes the focus gets it. A button that is disabled or gone does not, and then the title does.
 */
export function returnFocus(event: Event, ...targets: (HTMLElement | null | undefined)[]): void {
  event.preventDefault()
  for (const target of targets) {
    target?.focus()
    if (target && document.activeElement === target) return
  }
  focusPageTitle()
}
