import * as React from "react"

import { cn } from "@/lib/utils"

const controls =
  "a[href],button,input,select,textarea,summary,iframe,audio[controls],video[controls],[contenteditable],[tabindex]"

/** Whether Tab stops at something inside. */
function hasTabStop(root: HTMLElement): boolean {
  return [...root.querySelectorAll<HTMLElement>(controls)].some(
    (element) =>
      element.tabIndex >= 0 &&
      !element.matches(":disabled,[inert] *") &&
      element.getClientRects().length > 0 &&
      getComputedStyle(element).visibility !== "hidden"
  )
}

/**
 * True while the content is higher than the area and holds nothing that takes the focus. The keyboard then has no way
 * to scroll unless the area itself takes the focus.
 */
function useNeedsFocus(ref: React.RefObject<HTMLDivElement | null>): boolean {
  const [needed, setNeeded] = React.useState(false)
  // Before the dialog places the focus, so that it can go straight to the area.
  React.useLayoutEffect(() => {
    const area = ref.current
    if (!area) return
    const measure = () =>
      setNeeded(area.scrollHeight > area.clientHeight + 1 && !hasTabStop(area))
    measure()
    if (typeof ResizeObserver === "undefined") return
    const sizes = new ResizeObserver(measure)
    const watch = () => {
      sizes.disconnect()
      sizes.observe(area)
      for (const child of area.children) sizes.observe(child)
    }
    watch()
    const content = new MutationObserver(() => {
      watch()
      measure()
    })
    content.observe(area, {
      subtree: true,
      childList: true,
      attributes: true,
      attributeFilter: ["disabled", "hidden", "href", "inert", "tabindex"],
    })
    return () => {
      sizes.disconnect()
      content.disconnect()
    }
  }, [ref])
  React.useEffect(() => {
    const area = ref.current
    const box = area?.parentElement
    if (!needed || !area || !box) return
    // The dialog may have put the focus on the close button before its content was there. The keys scroll from there too.
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
      if (area.contains(event.target as Node)) return
      const page = area.clientHeight * 0.9
      const distance = {
        ArrowDown: 40, ArrowUp: -40, PageDown: page, PageUp: -page, End: area.scrollHeight, Home: -area.scrollHeight,
      }[event.key]
      if (distance === undefined) return
      event.preventDefault()
      area.scrollTop += distance
    }
    box.addEventListener("keydown", onKeyDown)
    return () => box.removeEventListener("keydown", onKeyDown)
  }, [needed, ref])
  return needed
}

/**
 * The part of a dialog, alert dialog or sheet that scrolls when it is higher than the screen. The box around it keeps
 * its place, and so does the close button. A new `step` starts at the top.
 *
 * When Tab goes round from the last control to the first one, the focus trap moves the focus without scrolling, so the
 * control is brought into view here. Opening the dialog also focuses a control, but then the title stays in view.
 *
 * Without a control in the content, the area is a tab stop itself, named like the dialog, and scrolls with the keys.
 */
export function OverlayBody({
  className,
  step,
  onFocus,
  ...props
}: React.ComponentProps<"div"> & { step?: React.Key }) {
  const ref = React.useRef<HTMLDivElement>(null)
  const needsFocus = useNeedsFocus(ref)
  const [name, setName] = React.useState<string>()
  React.useLayoutEffect(() => {
    if (ref.current) ref.current.scrollTop = 0
  }, [step])
  React.useLayoutEffect(() => {
    if (needsFocus)
      setName(ref.current?.parentElement?.getAttribute("aria-labelledby") ?? undefined)
  }, [needsFocus])
  return (
    <div
      ref={ref}
      data-slot="overlay-body"
      // Never without a tabindex: the focus would leave the dialog if the area lost it while focused.
      tabIndex={needsFocus ? 0 : -1}
      role={needsFocus ? "group" : undefined}
      aria-labelledby={needsFocus ? name : undefined}
      className={cn(
        "min-h-0 flex-auto scroll-py-6 overflow-y-auto overscroll-contain rounded-[inherit] wrap-break-word outline-none",
        // Only as a tab stop: a click can focus the area too, and the next key would draw a ring around all of it.
        needsFocus &&
          "focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid",
        className
      )}
      onFocus={(event) => {
        onFocus?.(event)
        const from = event.relatedTarget
        if (
          from &&
          event.target !== event.currentTarget &&
          event.currentTarget.parentElement?.contains(from) &&
          event.target.matches(":focus-visible")
        )
          event.target.scrollIntoView?.({ block: "nearest" })
      }}
      {...props}
    />
  )
}
