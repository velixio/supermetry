import { cn } from '@/lib/utils'

type LiveBadgeProps = {
  count: number
  enabled: boolean
  label: (count: number) => string
  enableLabel: string
  disableLabel: string
  muted?: boolean
  onToggle?: () => void
}

export function LiveBadge({
  count,
  enabled,
  label,
  enableLabel,
  disableLabel,
  muted = false,
  onToggle,
}: LiveBadgeProps) {
  const content = (
    <>
      <span aria-hidden="true" className="text-chart-1">
        ●{' '}
      </span>
      {/* Room for three digits, so that nothing beside it moves when the number arrives or grows. */}
      <span className="min-w-[7ch] whitespace-nowrap tabular-nums">{label(count)}</span>
    </>
  )
  const className = cn(
    'inline-flex h-8 items-center gap-2 rounded-md px-3 text-sm outline-none hover:bg-accent aria-pressed:bg-accent focus-visible:ring-2 focus-visible:ring-ring',
    muted && 'text-muted-foreground',
  )

  return onToggle ? (
    <button
      aria-label={enabled ? disableLabel : enableLabel}
      aria-pressed={enabled}
      className={className}
      type="button"
      onClick={onToggle}
    >
      {content}
    </button>
  ) : (
    // Off: the count changes up to once a second. It is read on demand.
    <output aria-live="off" className={className}>
      {content}
    </output>
  )
}
