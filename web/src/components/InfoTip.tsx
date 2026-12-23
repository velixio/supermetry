import { useRef, useState, type ReactNode } from 'react'
import { InfoIcon } from 'lucide-react'

import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip'
import { cn } from '@/lib/utils'
import { shell } from '@/messages/shell'

/**
 * Secondary explanation kept off the page: a small info icon whose text shows on hover, keyboard focus or tap.
 * Use it for detail a first-time reader may need but a regular one does not; the essential sentence stays visible.
 * Focus opens it, and while open the tooltip is the button's accessible description. A mouse click keeps it open: the
 * pointer has opened it already, and whoever clicks an info icon wants to read it. It closes when the pointer leaves.
 */
export function InfoTip({ children, label = shell.infoTip.moreInfo, className }: { children: ReactNode; label?: string; className?: string }) {
  const [open, setOpen] = useState(false)
  const pressing = useRef(false)
  const wasOpen = useRef(false)
  const pressType = useRef('')
  // Its own provider, so a tip works in any subtree (and in isolated renders) without app-level setup.
  return (
    <TooltipProvider>
    <Tooltip open={open} onOpenChange={(next) => {
      // Radix closes it when the button is pressed; the click decides instead.
      if (next || !pressing.current) setOpen(next)
    }}>
      <TooltipTrigger asChild>
        <button
          type="button"
          aria-label={label}
          className={cn('inline-flex size-4 shrink-0 items-center justify-center rounded-sm align-middle text-muted-foreground hover:text-foreground focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none', className)}
          onPointerDown={(event) => {
            pressing.current = true
            wasOpen.current = open
            pressType.current = event.pointerType
            setTimeout(() => { pressing.current = false }) // once every listener has seen the press
          }}
          // Touch screens have no hover: a tap toggles the tip, as do Enter and Space.
          onClick={(event) => {
            event.preventDefault() // otherwise Radix closes it on every click
            // A tap also moves the focus, which opens the tip before the click: what counts is the state before the tap.
            // The type comes from the press, because WebKit calls the click of a tap a mouse click, and some browsers
            // give a click no type. A click by keyboard has no detail.
            const pointer = event.detail ? pressType.current : ''
            setOpen(pointer === 'mouse' || !(pointer ? wasOpen.current : open))
          }}
          data-slot="info-tip"
        >
          <InfoIcon aria-hidden="true" className="size-3.5" />
        </button>
      </TooltipTrigger>
      {/* hideWhenDetached: it does not float over the edge of a box that the button scrolled out of. */}
      <TooltipContent hideWhenDetached className="max-w-xs text-pretty">{children}</TooltipContent>
    </Tooltip>
    </TooltipProvider>
  )
}
