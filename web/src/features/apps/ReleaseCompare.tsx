import { Link } from '@tanstack/react-router'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { fmt } from '@/lib/format'
import { appsMoreReleases as t } from '@/messages/appsMoreReleases'

import { AppFilters } from './AppFilters'
import { AvailableFrom } from './AvailableFrom'
import { useCompareReleases, type AppReleaseDetailData } from './api'
import { formatDeltaPp, formatRate } from './format'
import { ReleaseIssueList } from './ReleaseDetail'
import { appSearchInput, type AppSearch } from './search'

function Column({ org, site, search, data }: { org: string; site: string; search: AppSearch; data: AppReleaseDetailData }) {
  const row = (label: string, value: string) => (
    <div className="flex justify-between gap-2 text-sm"><dt className="text-muted-foreground">{label}</dt><dd className="tabular-nums">{value}</dd></div>
  )
  return (
    <Card>
      <CardHeader>
        <CardTitle className="leading-snug wrap-anywhere"><Link className="underline" to="/app/$org/$site/releases/$release" params={{ org, site, release: data.release }} search={appSearchInput({ ...search, release: undefined })}>{data.release}</Link></CardTitle>
        <CardDescription>{data.health_source === 'events' ? t.compare.ratesFromEvents : t.compare.ratesFromSessions}</CardDescription>
      </CardHeader>
      <CardContent>
        <dl className="flex flex-col gap-1" aria-label={t.compare.release(data.release)}>
          {row(t.common.crashFreeSessions, formatRate(data.health.crash_free_sessions))}
          {row(t.common.crashFreeUsers, formatRate(data.health.crash_free_users))}
          {row(t.common.sessions, fmt.number(data.health.sessions))}
          {row(t.common.adoption, formatRate(data.health.adoption))}
          {row(t.common.newIssues, fmt.number(data.health.new_issues))}
          {row(t.compare.commits, fmt.number(data.commit_count))}
        </dl>
      </CardContent>
    </Card>
  )
}

export function ReleaseCompare({ org, site, siteId, timezone, search, a, b, onSearch }: {
  org: string; site: string; siteId: number; timezone: string; search: AppSearch; a: string; b: string; onSearch: (next: AppSearch) => void
}) {
  const compare = useCompareReleases(siteId, a, b, search, timezone)
  const back = <Link className="text-sm underline" to="/app/$org/$site/releases" params={{ org, site }} search={appSearchInput({ ...search, release: undefined })}>{t.common.allReleases}</Link>
  const header = <><PageHeader title={t.compare.title(a || '?', b || '?')} description={t.compare.description} actions={<>{back}<AppFilters siteId={siteId} timezone={timezone} search={search} onSearch={onSearch} /></>} /><AvailableFrom day={compare.data?.data_available_from} /></>
  if (a === '' || b === '') return <PageContainer>{header}<p className="text-sm text-muted-foreground">{t.compare.pickTwo}</p></PageContainer>
  if (compare.isPending) return <PageContainer>{header}<p role="status" className="text-sm text-muted-foreground">{t.compare.loading}</p></PageContainer>
  if (compare.isError) return <PageContainer>{header}<p role="alert" className="text-sm text-destructive">{compare.error.message}</p></PageContainer>
  const data = compare.data
  const issueDelta = data.delta.new_issues
  return (
    <PageContainer>
      {header}
      <div className="grid gap-4 md:grid-cols-3">
        <Column org={org} site={site} search={search} data={data.a} />
        <Column org={org} site={site} search={search} data={data.b} />
        <Card>
          <CardHeader><CardTitle>{t.compare.change}</CardTitle><CardDescription className="wrap-anywhere">{t.compare.comparedWith(data.b.release, data.a.release)}</CardDescription></CardHeader>
          <CardContent>
            <dl className="flex flex-col gap-1 text-sm" aria-label={t.compare.delta}>
              <div className="flex justify-between gap-2"><dt className="text-muted-foreground">{t.common.crashFreeSessions}</dt><dd className="tabular-nums">{formatDeltaPp(data.delta.crash_free_sessions)}</dd></div>
              <div className="flex justify-between gap-2"><dt className="text-muted-foreground">{t.common.crashFreeUsers}</dt><dd className="tabular-nums">{formatDeltaPp(data.delta.crash_free_users)}</dd></div>
              <div className="flex justify-between gap-2"><dt className="text-muted-foreground">{t.common.newIssues}</dt><dd className="tabular-nums">{issueDelta > 0 ? '+' : issueDelta < 0 ? '−' : ''}{fmt.number(Math.abs(issueDelta))}</dd></div>
            </dl>
          </CardContent>
        </Card>
      </div>
      <ReleaseIssueList org={org} site={site} title={t.compare.onlyIn(data.b.release)} description={t.compare.onlyInDescription(data.b.release, data.a.release)} issues={data.only_in_b} empty={t.compare.onlyInEmpty} />
    </PageContainer>
  )
}
