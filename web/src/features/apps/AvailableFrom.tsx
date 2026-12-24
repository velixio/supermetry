import { cn } from '@/lib/utils'
import { fmt } from '@/lib/format'
import { appsCore } from '@/messages/appsCore'

/**
 * Says from which day the numbers of a report are complete. Render it also while the report loads: screen readers
 * announce a text only in a region that was there before. Without a day it takes no space on the page.
 */
export function AvailableFrom({ day }: { day?: string }) {
  return <p role="status" className={cn(day ? 'rounded-md bg-muted px-3 py-2 text-sm text-muted-foreground' : 'sr-only')}>{day ? appsCore.availableFrom(fmt.date(day, 'UTC')) : null}</p>
}
