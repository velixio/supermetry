import { PanelRightIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { isApplePlatform } from '@/lib/shortcuts'
import { contextPanel as t } from '@/messages/contextPanel'

import { useContextPanel } from './ContextPanelProvider'

/** Ghost icon button at the end of the app header. Renders nothing without a ContextPanelProvider. */
export function ContextPanelToggle() {
  const { available, open, panelId, toggle, toggleRef } = useContextPanel()
  if (!available) return null
  const hint = isApplePlatform() ? '⌘ .' : 'Ctrl .'
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          ref={toggleRef}
          type="button"
          variant="ghost"
          size="icon-sm"
          className="text-muted-foreground max-md:h-11 max-md:w-[min(2.75rem,14vw)]"
          aria-label={t.label}
          aria-pressed={open}
          // Only reference the panel while it is in the DOM; a dangling id is invalid ARIA.
          aria-controls={open ? panelId : undefined}
          aria-keyshortcuts="Control+. Meta+."
          onClick={toggle}
        >
          <PanelRightIcon aria-hidden="true" />
        </Button>
      </TooltipTrigger>
      <TooltipContent>
        {t.label}
        <kbd className="ms-2 rounded-sm bg-background/20 px-1 text-[10px] font-medium">{hint}</kbd>
      </TooltipContent>
    </Tooltip>
  )
}
