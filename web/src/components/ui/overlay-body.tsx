import * as React from "react"

import { cn } from "@/lib/utils"

/**
 * The part of a dialog, alert dialog or sheet that scrolls when it is higher than the screen. The box around it keeps
 * its place, and so does the close button. A new `step` starts at the top.
 *
 * When Tab goes round from the last control to the first one, the focus trap moves the focus without scrolling, so the
 * control is brought into view here. Opening the dialog also focuses a control, but then the title stays in view.
 */
export function OverlayBody({
  className,
  step,
  onFocus,
  ...props
}: React.ComponentProps<"div"> & { step?: React.Key }) {
  const ref = React.useRef<HTMLDivElement>(null)
  React.useLayoutEffect(() => {
    if (ref.current) ref.current.scrollTop = 0
  }, [step])
  return (
    <div
      ref={ref}
      data-slot="overlay-body"
      className={cn(
        "min-h-0 flex-auto scroll-py-6 overflow-y-auto overscroll-contain rounded-[inherit] wrap-break-word",
        className
      )}
      onFocus={(event) => {
        onFocus?.(event)
        const from = event.relatedTarget
        if (
          from &&
          event.currentTarget.parentElement?.contains(from) &&
          event.target.matches(":focus-visible")
        )
          event.target.scrollIntoView?.({ block: "nearest" })
      }}
      {...props}
    />
  )
}
