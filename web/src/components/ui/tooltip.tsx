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
  return (
    <TooltipPrimitive.Root
      data-slot="tooltip"
      open={open ?? ownOpen}
      onOpenChange={(next) => {
        // Radix does not pass the reason, but calls this from its scroll listener. Only the trigger of an open
        // tooltip has the state "instant-open" or "delayed-open", and only one tooltip is open at a time.
        if (!next && window.event?.type === "scroll" && document.querySelector('[data-state$="-open"]:focus-visible')) return
        setOwnOpen(next)
        onOpenChange?.(next)
      }}
      {...props}
    />
  )
}

function TooltipTrigger({
  ...props
}: React.ComponentProps<typeof TooltipPrimitive.Trigger>) {
  return <TooltipPrimitive.Trigger data-slot="tooltip-trigger" {...props} />
}

function TooltipContent({
  className,
  sideOffset = 0,
  children,
  ...props
}: React.ComponentProps<typeof TooltipPrimitive.Content>) {
  return (
    <TooltipPrimitive.Portal>
      <TooltipPrimitive.Content
        data-slot="tooltip-content"
        sideOffset={sideOffset}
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
