import { knownZone } from '@/lib/format'
import { browserZone } from '@/lib/localTime'
import { cn } from '@/lib/utils'
import { uiFlows } from '@/messages/uiFlows'

/** Names the zone of the times below it: that of the project, not that of the browser. */
export function TimesIn({ timeZone, className }: { timeZone: string; className?: string }) {
  return <p className={cn('text-xs text-muted-foreground', className)}>{uiFlows.common.timesIn(knownZone(timeZone))}</p>
}

/** The same line, only for people whose browser has another zone: for pages with few dates or times. */
export function OtherZone({ timeZone, className }: { timeZone: string; className?: string }) {
  return knownZone(timeZone) === browserZone() ? null : <TimesIn timeZone={timeZone} className={className} />
}
