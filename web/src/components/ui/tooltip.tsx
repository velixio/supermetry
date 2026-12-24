"use client"

import * as React from "react"
import { cn } from "@/lib/utils"
import { Tooltip as TooltipPrimitive } from "radix-ui"

function TooltipProvider({
  delayDuration = 0,
  ...props
}: React.ComponentProps<typeof TooltipPrimitive.Provider>) {
  return (
    <TooltipPrimitive.Provider
      data-slot="tooltip-provider"
      delayDuration={delayDuration}
      {...props}
    />
  )
}

/** For the content: whether the tooltip is open, and its trigger. */
const TooltipState = React.createContext<{ open: boolean; trigger: React.RefObject<HTMLElement | null> } | null>(null)

/**
 * Radix closes a tooltip when anything around its trigger scrolls. Tabbing to a trigger outside the view scrolls the
 * page itself, so the tooltip closed as soon as it opened. With the keyboard focus on its trigger it now stays open
 * while scrolling, and moves along with the trigger; Escape and leaving the trigger still close it.
 */
function Tooltip({
  open,
  onOpenChange,
  ...props
}: Omit<React.ComponentProps<typeof TooltipPrimitive.Root>, "defaultOpen">) {
  const [ownOpen, setOwnOpen] = React.useState(false)
  const trigger = React.useRef<HTMLElement>(null)
  const isOpen = open ?? ownOpen
  const state = React.useMemo(() => ({ open: isOpen, trigger }), [isOpen])
  return (
    <TooltipState value={state}>
      <TooltipPrimitive.Root
        data-slot="tooltip"
        open={isOpen}
        onOpenChange={(next) => {
          // Radix does not pass the reason, but calls this from its scroll listener. Only the trigger of an open
          // tooltip has the state "instant-open" or "delayed-open", and only one tooltip is open at a time.
          if (!next && window.event?.type === "scroll" && document.querySelector('[data-state$="-open"]:focus-visible')) return
          setOwnOpen(next)
          onOpenChange?.(next)
        }}
        {...props}
      />
    </TooltipState>
  )
}

function TooltipTrigger({
  ...props
}: Omit<React.ComponentProps<typeof TooltipPrimitive.Trigger>, "ref">) {
  const trigger = React.use(TooltipState)?.trigger
  return <TooltipPrimitive.Trigger ref={trigger as React.Ref<HTMLButtonElement> | undefined} data-slot="tooltip-trigger" {...props} />
}

/** Whether the trigger of an open tooltip is scrolled out of view. */
function useTriggerAway(enabled: boolean) {
  const { open = false, trigger } = React.use(TooltipState) ?? {}
  const [away, setAway] = React.useState(false)
  React.useEffect(() => {
    const node = trigger?.current
    if (!enabled || !open || !node || typeof IntersectionObserver === "undefined") return
    const observer = new IntersectionObserver((entries) => setAway(!entries.at(-1)!.isIntersecting))
    observer.observe(node)
    return () => { observer.disconnect(); setAway(false) }
  }, [enabled, open, trigger])
  return away
}

/**
 * With `hideWhenDetached` the tooltip goes while its trigger is scrolled out of view, and comes back with it. Radix
 * would only make it invisible, and an invisible tooltip takes the Escape meant for the dialog around it.
 */
function TooltipContent({
  className,
  sideOffset = 0,
  hideWhenDetached = false,
  children,
  ...props
}: React.ComponentProps<typeof TooltipPrimitive.Content>) {
  if (useTriggerAway(hideWhenDetached)) return null
  return (
    <TooltipPrimitive.Portal>
      <TooltipPrimitive.Content
        data-slot="tooltip-content"
        sideOffset={sideOffset}
        hideWhenDetached={hideWhenDetached}
        className={cn(
          "z-50 w-fit origin-(--radix-tooltip-content-transform-origin) animate-in rounded-md bg-foreground px-3 py-1.5 text-xs text-balance text-background fade-in-0 zoom-in-95 data-[side=bottom]:slide-in-from-top-2 data-[side=left]:slide-in-from-right-2 data-[side=right]:slide-in-from-left-2 data-[side=top]:slide-in-from-bottom-2 data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=closed]:zoom-out-95",
          className
        )}
        {...props}
      >
        {children}
        <TooltipPrimitive.Arrow className="z-50 size-2.5 translate-y-[calc(-50%_-_2px)] rotate-45 rounded-[2px] bg-foreground fill-foreground" />
      </TooltipPrimitive.Content>
    </TooltipPrimitive.Portal>
  )
}

export { Tooltip, TooltipTrigger, TooltipContent, TooltipProvider }
