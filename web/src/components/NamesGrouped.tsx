import { ui } from '@/messages/ui'

type Answer = { meta?: { names_grouped?: boolean } }

/** The line under a list of names when some days count those with few visitors under "Other". */
export function NamesGrouped({ report, className = '' }: { report?: Answer; className?: string }) {
  return report?.meta?.names_grouped ? <p className={`text-xs text-muted-foreground ${className}`}>{ui.breakdown.namesGrouped}</p> : null
}
