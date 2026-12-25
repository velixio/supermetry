import { knownZone } from '@/lib/format'
import { cn } from '@/lib/utils'
import { uiFlows } from '@/messages/uiFlows'

/** Names the zone of the times below it: that of the project, not that of the browser. */
export function TimesIn({ timeZone, className }: { timeZone: string; className?: string }) {
  return <p className={cn('text-xs text-muted-foreground', className)}>{uiFlows.common.timesIn(knownZone(timeZone))}</p>
}
