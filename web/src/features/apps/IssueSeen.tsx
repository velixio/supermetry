import { fmt } from '@/lib/format'
import { formatRelativeTime } from '@/lib/i18n/intl'

export function IssueSeen({ value, timezone, now }: { value: string; timezone: string; now: number }) {
  const age = (now - Date.parse(value)) / 1000
  const exact = `${fmt.dateTime(value, timezone, 'medium')} · ${timezone}`
  const recent = age >= 0 && age < 86400
  const text = !recent ? fmt.dateTime(value, timezone)
    : age < 60 ? formatRelativeTime(-Math.floor(age), 'second')
    : age < 3600 ? formatRelativeTime(-Math.floor(age / 60), 'minute')
    : formatRelativeTime(-Math.floor(age / 3600), 'hour')
  return (
    <time dateTime={value} title={exact} aria-label={exact} className="block text-xs tabular-nums">
      {text}
      {recent && <span className="block text-muted-foreground">{fmt.time(value, timezone)}</span>}
    </time>
  )
}
