import { useState } from 'react'

import { Flag } from '@/components/Flag'
import { InspectButton } from '@/components/InspectButton'
import { Button } from '@/components/ui/button'
import { countryLabel, normalizeCountryCode } from '@/lib/country'
import { fmt } from '@/lib/format'
import { inspectTargetFor, sameInspect, type InspectControl } from '@/lib/inspect'
import { cn } from '@/lib/utils'
import { ui } from '@/messages/ui'

import type { TrafficMetric } from './trafficGrid'
import { pagesReportMap } from '@/messages/pagesReportMap'

export type CountryMetricRow = { country: string; visitors: number; pageviews: number }

type CountryTableProps = {
  rows: CountryMetricRow[]
  metric: TrafficMetric
  selectedCountry?: string
  activeCountry?: string
  onActiveChange(country?: string): void
  onSelect(country: string): void
  inspect?: InspectControl
}

export function CountryTable({ rows, metric, selectedCountry, activeCountry, onActiveChange, onSelect, inspect }: CountryTableProps) {
  const [expanded, setExpanded] = useState(false)
  const normalized = rows
    .map((row) => ({ ...row, country: normalizeCountryCode(row.country) ?? '' }))
    .filter((row) => row.country && row[metric] > 0)
    .sort((left, right) => right[metric] - left[metric] || left.country.localeCompare(right.country))
  const total = normalized.reduce((sum, row) => sum + row[metric], 0)
  const maximum = normalized[0]?.[metric] ?? 0
  const visible = expanded ? normalized : normalized.slice(0, 6)

  return (
    <div className="min-w-0">
      <ol
        className={cn('grid gap-x-1.5 gap-y-1', inspect ? 'grid-cols-[1.25rem_minmax(0,1fr)_auto_auto]' : 'grid-cols-[1.25rem_minmax(0,1fr)_auto]')}
        aria-label={pagesReportMap.countries.listLabel}
      >
        {visible.map((row, index) => {
          const value = row[metric]
          const share = total > 0 ? (value / total) * 100 : 0
          const label = countryLabel(row.country)
          const active = row.country === activeCountry
          return (
            <li key={row.country} className="col-span-full grid grid-cols-subgrid items-center">
              <span className="text-end text-xs tabular-nums text-muted-foreground" aria-hidden="true">{index + 1}</span>
              <button
                aria-label={pagesReportMap.countries.row(label, index + 1, pagesReportMap.count[metric](value), fmt.percent(share))}
                aria-pressed={row.country === selectedCountry}
                className={cn(
                  'min-w-0 rounded-md px-1.5 py-1.5 text-start outline-none transition-colors hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring',
                  active || row.country === selectedCountry ? 'bg-muted' : null,
                )}
                data-active={active || undefined}
                type="button"
                onBlur={() => onActiveChange(undefined)}
                onClick={() => onSelect(row.country)}
                onFocus={() => onActiveChange(row.country)}
                onMouseEnter={() => onActiveChange(row.country)}
                onMouseLeave={() => onActiveChange(undefined)}
              >
                <span className="flex min-w-0 items-center gap-2">
                  <Flag code={row.country} />
                  <span className="whitespace-normal break-words text-sm leading-tight" data-country-name>{label}</span>
                </span>
                <span aria-label={pagesReportMap.countries.share(label)} className="sr-only" data-share={share.toFixed(1)}>{fmt.percent(share)}</span>
                <span aria-hidden="true" className="mt-1 block h-1 overflow-hidden rounded-sm bg-muted-foreground/15">
                  <span className="block h-full rounded-sm bg-chart-1" style={{ width: `${(value / maximum) * 100}%` }} />
                </span>
              </button>
              <span className="text-end text-sm tabular-nums">{fmt.number(value)}</span>
              {(() => {
                const target = inspectTargetFor('country', [row.country])
                if (!inspect || !target || !inspect.can(target)) return null
                return <InspectButton label={ui.inspector.inspectValue(label)} pressed={sameInspect(inspect.selected, target)} onInspect={(origin) => inspect.open(target, origin)} />
              })()}
            </li>
          )
        })}
      </ol>
      {normalized.length > 6 ? (
        <Button className="mt-2 w-full" size="sm" variant="ghost" onClick={() => setExpanded((value) => !value)}>
          {expanded ? pagesReportMap.countries.showFewer : pagesReportMap.countries.showAll}
        </Button>
      ) : null}
    </div>
  )
}
