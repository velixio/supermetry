import { Card, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { fmt } from '@/lib/format'
import { appsMoreProduct as t } from '@/messages/appsMoreProduct'

import { AvailableFrom } from '../AvailableFrom'
import type { AppSearch } from '../search'
import { formatSeconds, useEngagement } from './api'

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

const decimal = (value: number | null) => (value === null ? t.common.notAvailable : value.toFixed(1))

/** pageDay is the day the page already names as the first complete one; sessions can start a day later than stored totals. */
export function EngagementCard({ siteId, search, timezone, pageDay }: { siteId: number; search: AppSearch; timezone: string; pageDay?: string }) {
  const engagement = useEngagement(siteId, search, timezone)
  if (engagement.isPending) return <p role="status" className="text-sm text-muted-foreground">{t.engagement.loading}</p>
  if (engagement.isError) return <p role="alert" className="text-sm text-destructive">{engagement.error.message}</p>
  const data = engagement.data
  return (
    <>
      {data.data_available_from && data.data_available_from !== pageDay ? <AvailableFrom day={data.data_available_from} /> : null}
      <div className="grid grid-cols-2 max-sm:grid-cols-[repeat(auto-fit,minmax(min(100%,7rem),1fr))] gap-4 md:grid-cols-5" aria-label={t.engagement.label}>
        <Tile label={t.engagement.sessions}>{fmt.number(data.sessions)}</Tile>
        <Tile label={t.engagement.sessionsPerUser}>{decimal(data.sessions_per_user)}</Tile>
        <Tile label={t.engagement.meanSessionLength}>{formatSeconds(data.mean_session_seconds)}</Tile>
        <Tile label={t.engagement.medianSessionLength}>{formatSeconds(data.median_session_seconds)}</Tile>
        <Tile label={t.engagement.screensPerSession}>{decimal(data.screens_per_session)}</Tile>
      </div>
    </>
  )
}
