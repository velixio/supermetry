import { CartesianGrid, Line, LineChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'

import { ErrorState } from '@/components/ErrorState'
import { InfoTip } from '@/components/InfoTip'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { fmt } from '@/lib/format'
import { appsMoreProduct as t } from '@/messages/appsMoreProduct'

import { AppFilters } from '../AppFilters'
import { AvailableFrom } from '../AvailableFrom'
import { formatDay, tooltipStyles } from '../format'
import type { AppSearch } from '../search'
import { AdoptionCard } from './AdoptionCard'
import { formatStickiness, useActiveUsers, useEngagement } from './api'
import { EngagementCard } from './EngagementCard'
import { FeatureSets } from './FeatureSets'

function Tile({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <Card>
      <CardHeader>
        <CardDescription>{label}</CardDescription>
        <CardTitle className="text-2xl tabular-nums">{children}</CardTitle>
      </CardHeader>
    </Card>
  )
}

export function ActiveUsersPage({ siteId, timezone, search, onSearch, canEdit }: {
  siteId: number; timezone: string; search: AppSearch; onSearch: (next: AppSearch) => void; canEdit: boolean
}) {
  const active = useActiveUsers(siteId, search, timezone)
  const engagement = useEngagement(siteId, search, timezone)
  // Sessions can start a day later than the stored totals: one line names the later day, once both are known.
  const days = [active.data?.data_available_from, engagement.data?.data_available_from].filter((day) => day !== undefined)
  const availableFrom = active.data && !engagement.isPending ? days.sort().at(-1) : undefined
  const header = <><PageHeader title={t.activeUsers.title} description={t.activeUsers.description} actions={<AppFilters siteId={siteId} timezone={timezone} search={search} onSearch={onSearch} />} /><AvailableFrom day={availableFrom} text={t.activeUsers.availableFrom} /></>
  if (active.isPending) return <PageContainer>{header}<p role="status" className="text-sm text-muted-foreground">{t.activeUsers.loading}</p></PageContainer>
  if (active.isError) return <PageContainer>{header}<ErrorState level="page" detail={active.error.message} error={active.error} onRetry={() => void active.refetch()} /></PageContainer>
  const data = active.data
  const last = data.series.at(-1)
  const chart = data.series
  const newInstalls = data.new_installs.reduce((sum, item) => sum + item.count, 0)
  return (
    <PageContainer>
      {header}
      <div className="grid grid-cols-2 max-sm:grid-cols-[repeat(auto-fit,minmax(min(100%,7rem),1fr))] gap-4 md:grid-cols-5" aria-label={t.activeUsers.activeInstalls}>
        <Tile label={t.activeUsers.dauLatest}>{fmt.number(last?.dau ?? 0)}</Tile>
        <Tile label={t.activeUsers.wau}>{fmt.number(last?.wau ?? 0)}</Tile>
        <Tile label={t.activeUsers.mau}>{fmt.number(last?.mau ?? 0)}</Tile>
        <Tile label={t.activeUsers.stickiness}>{formatStickiness(data.stickiness)}</Tile>
        <Tile label={t.activeUsers.newInstalls}>{fmt.number(newInstalls)}</Tile>
      </div>
      <Card>
        <CardHeader><CardTitle>{t.activeUsers.activeInstalls} <InfoTip label={t.activeUsers.aboutActiveInstalls}>{t.activeUsers.activeInstallsTip}</InfoTip></CardTitle></CardHeader>
        <CardContent>
          {chart.length === 0 ? <p className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">{t.activeUsers.empty}</p> : (
            <div dir="ltr" className="h-64" role="img" aria-label={t.activeUsers.chart}>
              <ResponsiveContainer width="100%" height="100%">
                <LineChart accessibilityLayer data={chart}>
                  <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 3" />
                  <XAxis tickFormatter={formatDay} dataKey="day" tickLine={false} axisLine={false} minTickGap={24} />
                  <YAxis allowDecimals={false} tickLine={false} axisLine={false} width={40} />
                  <Tooltip labelFormatter={formatDay} {...tooltipStyles} />
                  <Line dataKey="dau" name={t.activeUsers.dau} stroke="var(--chart-1)" dot={false} />
                  <Line dataKey="wau" name={t.activeUsers.wau} stroke="var(--chart-2)" dot={false} />
                  <Line dataKey="mau" name={t.activeUsers.mau} stroke="var(--chart-3)" dot={false} />
                </LineChart>
              </ResponsiveContainer>
            </div>
          )}
        </CardContent>
      </Card>
      <EngagementCard siteId={siteId} search={search} timezone={timezone} />
      <AdoptionCard siteId={siteId} search={search} timezone={timezone} />
      <FeatureSets siteId={siteId} search={search} timezone={timezone} canEdit={canEdit} />
    </PageContainer>
  )
}
