import { cn } from '@/lib/utils'
import { fmt } from '@/lib/format'
import { appsCore } from '@/messages/appsCore'

/**
 * Says from which day the numbers of a report are complete. Render it also while the report loads: screen readers
 * announce a text only in a region that was there before. Without a day it takes no space on the page.
 * A page on which not every number is complete from that day has its own text.
 */
export function AvailableFrom({ day, text = appsCore.availableFrom }: { day?: string; text?: (date: string) => string }) {
  return <p role="status" className={cn(day ? 'rounded-md bg-muted px-3 py-2 text-sm text-muted-foreground' : 'sr-only')}>{day ? text(fmt.date(day, 'UTC')) : null}</p>
}
