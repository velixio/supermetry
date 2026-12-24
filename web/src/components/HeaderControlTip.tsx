import { useRef, useState, type ReactNode } from 'react'

import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip'

/** The button is an icon and the label is hidden while the header is narrow (see HeaderFilters). */
export const headerIconButton = '@max-[55rem]/filters:size-9 @max-[55rem]/filters:p-0!'
export const headerIconLabel = '@max-[55rem]/filters:hidden'

/** The tooltip of a header button; it shows only while the label (`data-control-label`) is hidden. */
export function HeaderControlTip({ label, children }: { label: string; children: ReactNode }) {
  const [open, setOpen] = useState(false)
  const root = useRef<HTMLSpanElement>(null)
  const labelHidden = () => root.current?.querySelector('[data-control-label]')?.getClientRects().length === 0
  return (
    <span ref={root} className="contents">
      <TooltipProvider>
        <Tooltip open={open} onOpenChange={(next) => setOpen(next && labelHidden())}>
          <TooltipTrigger asChild>{children}</TooltipTrigger>
          <TooltipContent>{label}</TooltipContent>
        </Tooltip>
      </TooltipProvider>
    </span>
  )
}
