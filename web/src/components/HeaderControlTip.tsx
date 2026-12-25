import { useRef, useState, type ReactNode } from 'react'

import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip'

/** The button is an icon and the label is hidden while the header is narrow (see HeaderFilters). */
export const headerIconButton = '@max-[55rem]/filters:size-9 @max-[55rem]/filters:p-0!'
export const headerIconLabel = '@max-[55rem]/filters:hidden'

/** The tooltip of a header button; it shows only while the label (`data-control-label`) is hidden or cut off. */
export function HeaderControlTip({ label, children }: { label: string; children: ReactNode }) {
  const [open, setOpen] = useState(false)
  const root = useRef<HTMLSpanElement>(null)
  const labelIncomplete = () => {
    const text = root.current?.querySelector('[data-control-label]')
    if (!text) return false
    // A few pixels of height can be the accents of a script, not another line.
    return text.getClientRects().length === 0 || text.scrollWidth > text.clientWidth || text.scrollHeight > text.clientHeight + 6
  }
  return (
    <span ref={root} className="contents">
      <TooltipProvider>
        <Tooltip open={open} onOpenChange={(next) => setOpen(next && labelIncomplete())}>
          <TooltipTrigger asChild>{children}</TooltipTrigger>
          <TooltipContent className="max-w-[min(24rem,calc(100vw-2rem))] wrap-anywhere">{label}</TooltipContent>
        </Tooltip>
      </TooltipProvider>
    </span>
  )
}
