import { Link } from '@tanstack/react-router'
import { CircleCheckIcon, CircleXIcon, TriangleAlertIcon } from 'lucide-react'

import { ErrorState } from '@/components/ErrorState'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Button } from '@/components/ui/button'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { fmt } from '@/lib/format'
import { appsCore } from '@/messages/appsCore'

import { AppListEmpty } from './AppEmptyState'
import { AppFilters } from './AppFilters'
import { AvailableFrom } from './AvailableFrom'
import { useAppCompatibility } from './api'
import { formatRate } from './format'
import { APP_PLATFORMS, hasAppFilters, type AppSearch } from './search'

export type Tone = 'good' | 'warn' | 'bad' | 'none'

/** Crash-free users bands: 99% and above is healthy, 95% to 99% needs a look, below 95% is bad. */
export function crashFreeTone(rate: number | null): Tone {
  if (rate === null) return 'none'
  return rate >= 0.99 ? 'good' : rate >= 0.95 ? 'warn' : 'bad'
}

// A sign besides the colour, for readers who cannot tell the colours apart.
const TONE_ICON = { good: CircleCheckIcon, warn: TriangleAlertIcon, bad: CircleXIcon }

const TONE_COLOR: Record<Exclude<Tone, 'none'>, string> = { good: 'var(--chart-2)', warn: 'var(--chart-4)', bad: 'var(--chart-1)' }

export function CompatibilityMatrix({ org, site, siteId, timezone, search, onSearch }: {
  org: string; site: string; siteId: number; timezone: string; search: AppSearch; onSearch: (next: AppSearch) => void
}) {
  const t = appsCore.compatibility
  const compat = useAppCompatibility(siteId, search, timezone)
  const chips: [string, string | undefined][] = [[t.allPlatforms, undefined], ...APP_PLATFORMS.map((value): [string, string] => [value, value])]
  return (
    <PageContainer>
      <PageHeader title={t.title} description={t.description} actions={<AppFilters siteId={siteId} timezone={timezone} search={search} onSearch={onSearch} hidePlatform />} />
      <div className="flex flex-wrap gap-2" role="group" aria-label={t.platform}>
        {chips.map(([label, value]) => (
          <Button key={label} type="button" size="sm" variant={search.platform === value ? 'default' : 'outline'} aria-pressed={search.platform === value} onClick={() => onSearch({ ...search, platform: value })}>{label}</Button>
        ))}
      </div>
      <AvailableFrom day={compat.data?.data_available_from} />
      {compat.isPending ? <p role="status" className="text-sm text-muted-foreground">{t.loading}</p> : null}
      {compat.isError ? <ErrorState level="page" detail={compat.error.message} error={compat.error} onRetry={() => void compat.refetch()} /> : null}
      {compat.data && compat.data.rows.length === 0 ? <AppListEmpty text={t.noReports} org={org} site={site} filtered={hasAppFilters(search)} /> : null}
      {compat.data && compat.data.rows.length > 0 ? (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t.platform}</TableHead><TableHead>{t.osVersion}</TableHead><TableHead>{t.arch}</TableHead><TableHead>{t.device}</TableHead>
              <TableHead className="text-end">{t.events}</TableHead><TableHead className="text-end">{t.crashes}</TableHead><TableHead className="text-end">{t.installs}</TableHead>
              <TableHead className="text-end">{t.crashFreeUsers}</TableHead><TableHead>{t.topIssues}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {compat.data.rows.map((row) => {
              const tone = crashFreeTone(row.crash_free_users)
              const Icon = tone === 'none' ? null : TONE_ICON[tone]
              return (
                <TableRow key={`${row.platform}/${row.os_version}/${row.arch}/${row.device_class}`}>
                  <TableCell>{row.platform}</TableCell><TableCell>{row.os_version}</TableCell><TableCell>{row.arch}</TableCell><TableCell>{row.device_class}</TableCell>
                  <TableCell className="text-end tabular-nums">{fmt.number(row.events)}</TableCell>
                  <TableCell className="text-end tabular-nums">{fmt.number(row.crashes)}</TableCell>
                  <TableCell className="text-end tabular-nums">{fmt.number(row.installs)}</TableCell>
                  <TableCell className="text-end">
                    <span data-tone={tone} className="inline-flex items-center gap-1 rounded px-2 py-0.5 tabular-nums" style={tone === 'none' ? undefined : { backgroundColor: `color-mix(in oklab, ${TONE_COLOR[tone]} 30%, transparent)` }}>{Icon ? <Icon aria-hidden="true" className="size-3.5" /> : null}{formatRate(row.crash_free_users)}{tone === 'none' ? null : <> <span className="sr-only">{t.tones[tone]}</span></>}</span>
                  </TableCell>
                  <TableCell className="whitespace-normal">
                    <ul className="flex flex-col gap-1">
                      {row.top_issues.map((issue) => (
                        <li key={issue.id}><Link className="text-sm underline-offset-2 hover:underline" to="/app/$org/$site/issues/$issue" params={{ org, site, issue: String(issue.id) }}>{issue.title}</Link></li>
                      ))}
                    </ul>
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      ) : null}
    </PageContainer>
  )
}
