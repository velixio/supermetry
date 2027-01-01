import { GlobeIcon } from 'lucide-react'

import { Flag } from '@/components/Flag'
import { cn } from '@/lib/utils'
import { countryName, normalizeCountryCode } from '@/lib/country'
import { shell } from '@/messages/shell'

export function Location({ city, country, truncate, wrap }: { truncate?: boolean; wrap?: boolean; city?: string | null; country?: string | null }) {
  const cleanCity = city?.trim()
  const code = normalizeCountryCode(country ?? '')
  const name = code ? countryName(code) : undefined
  const label = [cleanCity, name].filter(Boolean).join(', ')

  return (
    <span className={cn('flex min-w-0 items-center gap-2', !wrap && 'whitespace-nowrap')}>
      {code ? <Flag code={code} className="h-3 w-4" /> : (
        <GlobeIcon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" data-testid={!label ? 'location-unknown-icon' : undefined} />
      )}
      <span className={truncate ? 'truncate' : wrap ? 'min-w-0 wrap-anywhere' : undefined} title={truncate ? label || shell.unknown : undefined}>{label || shell.unknown}</span>
    </span>
  )
}
