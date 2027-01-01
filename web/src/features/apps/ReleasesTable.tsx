import { Link } from '@tanstack/react-router'
import { useState } from 'react'

import { ErrorState } from '@/components/ErrorState'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { OtherZone } from '@/components/TimesIn'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { fmt } from '@/lib/format'
import { appsMoreReleases as t } from '@/messages/appsMoreReleases'

import { AppListEmpty } from './AppEmptyState'
import { AppFilters } from './AppFilters'
import { AvailableFrom } from './AvailableFrom'
import { useAppReleases } from './api'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from './CardTable'
import { formatRate } from './format'
import { CutName } from './ReleaseName'
import { appSearchInput, hasAppFilters, type AppSearch } from './search'

export function ReleasesTable({ org, site, siteId, timezone, search, onSearch }: {
  org: string; site: string; siteId: number; timezone: string; search: AppSearch; onSearch: (next: AppSearch) => void
}) {
  const releases = useAppReleases(siteId, search, timezone)
  const filters = appSearchInput({ ...search, release: undefined })
  const [picked, setPicked] = useState<string[]>([])
  const toggle = (release: string, on: boolean) => setPicked((current) => on ? (current.includes(release) ? current : [...current, release].slice(-2)) : current.filter((item) => item !== release))
  const issuesLink = (release: string, status: 'all' | 'regressed', count: number) => count === 0
    ? <span className="text-muted-foreground">0</span>
    : <Link className="underline max-sm:inline-block max-sm:min-h-6 max-sm:min-w-6" to="/app/$org/$site/issues" params={{ org, site }} search={{ ...filters, release, status }}>{fmt.number(count)}</Link>
  const note = (source: string) => source === 'events' ? <span className="block text-xs font-normal text-muted-foreground">{t.common.eventsNote}</span> : null
  return (
    <PageContainer>
      <PageHeader title={t.table.title} description={t.table.description} actions={<>
        {picked.length === 2
          ? <Button asChild variant="outline" size="sm" className="max-sm:h-auto max-sm:max-w-full max-sm:whitespace-normal max-sm:wrap-anywhere"><Link to="/app/$org/$site/releases/compare" params={{ org, site }} search={{ ...filters, a: picked[0], b: picked[1] }}>{t.table.compareSelected}</Link></Button>
          : <Button variant="outline" size="sm" className="max-sm:h-auto max-sm:max-w-full max-sm:whitespace-normal max-sm:wrap-anywhere" disabled>{t.table.compareSelected}</Button>}
        <AppFilters siteId={siteId} timezone={timezone} search={search} onSearch={onSearch} />
      </>} />
      <AvailableFrom day={releases.data?.data_available_from} />
      {(releases.data?.releases.length ?? 0) > 1 ? <p className="text-sm text-muted-foreground">{t.table.compareHint}</p> : null}
      {releases.isPending ? <p role="status" className="text-sm text-muted-foreground">{t.table.loading}</p> : null}
      {releases.isError ? <ErrorState level="page" detail={releases.error.message} error={releases.error} onRetry={() => void releases.refetch()} /> : null}
      {releases.data && releases.data.releases.length === 0 ? <AppListEmpty text={t.table.empty} org={org} site={site} filtered={hasAppFilters(search)} /> : null}
      {releases.data?.releases.length ? <OtherZone timeZone={timezone} /> : null}
      {releases.data && releases.data.releases.length > 0 ? (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-8"><span className="sr-only">{t.table.compare}</span></TableHead><TableHead>{t.table.release}</TableHead><TableHead>{t.table.firstSeen}</TableHead><TableHead>{t.table.lastSeen}</TableHead>
              <TableHead className="text-end">{t.common.adoption}</TableHead><TableHead className="text-end">{t.common.crashFreeSessions}</TableHead><TableHead className="text-end">{t.common.crashFreeUsers}</TableHead><TableHead className="text-end">{t.common.sessions}</TableHead><TableHead className="text-end">{t.table.installs}</TableHead>
              <TableHead className="text-end">{t.common.newIssues}</TableHead><TableHead className="text-end">{t.table.regressed}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {releases.data.releases.map((item) => (
              <TableRow key={item.release} className="max-sm:grid-cols-[auto_minmax(0,1fr)]">
                <TableCell><Checkbox className="max-sm:size-6" aria-label={t.table.compareRelease(item.release)} checked={picked.includes(item.release)} onCheckedChange={(on) => toggle(item.release, on === true)} /></TableCell>
                <TableCell className="font-medium" title={item.release}><Link className="underline" to="/app/$org/$site/releases/$release" params={{ org, site, release: item.release }} search={filters}><CutName name={item.release} className="max-w-60 max-sm:max-w-full" /></Link></TableCell>
                <TableCell label={t.table.firstSeen}>{fmt.date(item.first_seen, timezone)}</TableCell>
                <TableCell label={t.table.lastSeen}>{fmt.date(item.last_seen, timezone)}</TableCell>
                <TableCell label={t.common.adoption} className="text-end tabular-nums">{formatRate(item.adoption)}</TableCell>
                <TableCell label={t.common.crashFreeSessions} className="text-end tabular-nums">{formatRate(item.crash_free_sessions)}{note(item.health_source)}</TableCell>
                <TableCell label={t.common.crashFreeUsers} className="text-end tabular-nums">{formatRate(item.crash_free_users)}{note(item.health_source)}</TableCell>
                <TableCell label={t.common.sessions} className="text-end tabular-nums">{fmt.number(item.sessions)}</TableCell>
                <TableCell label={t.table.installs} className="text-end tabular-nums">{fmt.number(item.installs)}</TableCell>
                <TableCell label={t.common.newIssues} className="text-end tabular-nums">{issuesLink(item.release, 'all', item.new_issues)}</TableCell>
                <TableCell label={t.table.regressed} className="text-end tabular-nums">{issuesLink(item.release, 'regressed', item.regressed_issues)}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      ) : null}
    </PageContainer>
  )
}
