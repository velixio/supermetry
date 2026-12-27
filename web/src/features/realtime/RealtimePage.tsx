import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { Bar, BarChart, ResponsiveContainer, Tooltip, XAxis } from 'recharts'
import {
  ActivityIcon,
  LaptopIcon,
  MonitorIcon,
  MousePointerClickIcon,
  SmartphoneIcon,
  TabletIcon,
} from 'lucide-react'

import { InfoTip } from '@/components/InfoTip'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { ErrorState } from '@/components/ErrorState'
import { Flag } from '@/components/Flag'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { countryName } from '@/lib/country'
import { fmt } from '@/lib/format'
import { useSourcesKept } from '@/lib/sources-kept'
import { useTimeseries } from '@/lib/stats'
import { en } from '@/messages/en'

import { useLiveState } from './liveConnection'
import { useRealtimePage } from './useRealtimePage'
import { activeLocale } from '@/lib/i18n/intl'
import { pagesReportRealtime } from '@/messages/pagesReportRealtime'

type RealtimePageProps = {
  siteId: number
  dateRange: { from: string; to: string }
  timezone: string
}

type RankedItem = { label: string; value: number; countryCode?: string }
type VisitorChartInterval = 'minute' | 'hour' | 'day'

function shiftDays(value: string, days: number): string {
  const date = new Date(`${value}T00:00:00Z`)
  if (Number.isNaN(date.getTime())) return value
  date.setUTCDate(date.getUTCDate() + days)
  return date.toISOString().slice(0, 10)
}

function numeric(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) ? value : 0
}

function chartLabel(value: string, interval: VisitorChartInterval, timezone: string): string {
  if (interval === 'minute') {
    return new Intl.DateTimeFormat(activeLocale(), {
      timeZone: timezone,
      hour: 'numeric',
      minute: '2-digit',
    }).format(new Date(value))
  }
  if (interval === 'hour') {
    const siteLocalBucket = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}$/.test(value)
    return new Intl.DateTimeFormat(activeLocale(), {
      timeZone: siteLocalBucket ? 'UTC' : timezone,
      hour: 'numeric',
    }).format(new Date(siteLocalBucket ? `${value}Z` : value))
  }
  return new Intl.DateTimeFormat(activeLocale(), {
    timeZone: 'UTC',
    month: 'short',
    day: 'numeric',
  }).format(new Date(`${value.slice(0, 10)}T12:00:00Z`))
}

function RankedList({ items, empty = pagesReportRealtime.ranked.empty }: { items: RankedItem[]; empty?: string }) {
  if (items.length === 0) return <p className="text-sm text-muted-foreground">{empty}</p>
  const maximum = Math.max(...items.map((item) => item.value), 1)
  return (
    <ol className="flex flex-col gap-1">
      {items.slice(0, 10).map((item, index) => (
        <li className="relative grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-3 rounded-md px-2 py-1.5 text-sm" key={`${item.label}:${index}`}>
          <span aria-hidden="true" className="absolute inset-y-1 inset-s-0 min-w-1.5 rounded-sm bg-chart-1/10 dark:bg-chart-1/15" style={{ width: `${Math.max(2, (item.value / maximum) * 100)}%` }} />
          <span className="relative flex min-w-0 items-center gap-2 truncate" title={item.label}>
            {item.countryCode ? <Flag code={item.countryCode} /> : null}
            <span dir="auto" className="truncate">{item.label}</span>
          </span>
          <span className="relative tabular-nums text-muted-foreground">{fmt.number(item.value)}</span>
        </li>
      ))}
    </ol>
  )
}

function RankedPanel({ title, children }: { title: string; children: ReactNode }) {
  return <section className="min-w-0"><h3 className="mb-2 text-sm font-medium">{title}</h3>{children}</section>
}

function relativeTime(timestamp: string, now: number): string {
  const elapsed = Math.max(0, Math.floor((now - new Date(timestamp).getTime()) / 1_000))
  if (elapsed < 60) return pagesReportRealtime.ago.seconds(elapsed)
  const minutes = Math.floor(elapsed / 60)
  if (minutes < 60) return pagesReportRealtime.ago.minutes(minutes)
  return pagesReportRealtime.ago.hours(Math.floor(minutes / 60))
}

function DeviceIcon({ device }: { device: string }) {
  const normalized = device.toLowerCase()
  if (normalized.includes('mobile') || normalized.includes('phone')) return <SmartphoneIcon aria-hidden="true" />
  if (normalized.includes('tablet')) return <TabletIcon aria-hidden="true" />
  if (normalized.includes('desktop')) return <MonitorIcon aria-hidden="true" />
  return <LaptopIcon aria-hidden="true" />
}

type ActivityItem = NonNullable<ReturnType<typeof useRealtimePage>['data']>['recent_activity'][number]

function ActivityFeed({ items }: { items: ActivityItem[] }) {
  const sourcesAreKept = useSourcesKept()
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1_000)
    return () => window.clearInterval(timer)
  }, [])
  const activity = useMemo(
    () => [...items].sort(
      (left, right) => new Date(right.timestamp).getTime() - new Date(left.timestamp).getTime(),
    ),
    [items],
  )

  return (
    <section aria-labelledby="recent-activity-title" className="py-4">
      <header className="mb-3 flex items-center justify-between gap-3">
        <div>
          <h2 id="recent-activity-title" className="font-medium">{pagesReportRealtime.activity.title}</h2>
          <p className="text-sm text-muted-foreground">{pagesReportRealtime.activity.description}</p>
        </div>
        <ActivityIcon aria-hidden="true" className="text-muted-foreground" />
      </header>
      {activity.length === 0 ? (
        <p className="py-8 text-center text-sm text-muted-foreground">{pagesReportRealtime.activity.waiting}</p>
      ) : (
        <ol>
          {activity.map((item, index) => (
            <li aria-label={pagesReportRealtime.activity.item} className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-3 py-3" key={`${item.timestamp}:${item.kind}:${index}`}>
              <span className="flex items-center gap-2 text-muted-foreground">
                <Flag code={item.country_code} />
                <span className="hidden sm:inline">{item.city || pagesReportRealtime.activity.unknownCity}</span>
                <span className="[&_svg]:size-4"><DeviceIcon device={item.device} /></span>
              </span>
              <span className="min-w-0">
                <span className="flex min-w-0 items-center gap-2">
                  {item.kind === 'custom' ? <MousePointerClickIcon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" /> : null}
                  <span className="truncate text-sm font-medium">{item.kind === 'custom' ? item.event_name : item.page}</span>
                </span>
                <span className="block truncate text-xs text-muted-foreground">{pagesReportRealtime.activity.browserOnDevice(item.browser, item.device)}{sourcesAreKept ? ` · ${item.source || pagesReportRealtime.activity.directSource}` : ''}{item.kind === 'custom' && item.page ? ` · ${item.page}` : ''}</span>
              </span>
              <time className="text-xs tabular-nums text-muted-foreground" dateTime={item.timestamp}>{relativeTime(item.timestamp, now)}</time>
            </li>
          ))}
        </ol>
      )}
    </section>
  )
}

/** How the numbers are kept fresh. Only a change of this text is announced, not the numbers. */
function LiveStatus() {
  const state = useLiveState()
  return <p className="text-xs text-muted-foreground" data-live-state={state} role="status">{pagesReportRealtime.connection[state]}</p>
}

function BreakdownCard({ title, description, className, children }: { title: string; description?: string; className?: string; children: ReactNode }) {
  return (
    <Card className={className}>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
        {description ? <CardDescription>{description}</CardDescription> : null}
      </CardHeader>
      <CardContent>{children}</CardContent>
    </Card>
  )
}

export function RealtimePage({ siteId, dateRange, timezone }: RealtimePageProps) {
  const [chartInterval, setChartInterval] = useState<VisitorChartInterval>('minute')
  const realtime = useRealtimePage(siteId)
  const sourcesAreKept = useSourcesKept()
  const historicalInterval = chartInterval === 'day' ? 'day' : 'hour'
  const historicalRange = chartInterval === 'day'
    ? { from: shiftDays(dateRange.to, -29), to: dateRange.to }
    : dateRange
  const historical = useTimeseries({
    siteId,
    dateRange: historicalRange,
    metrics: ['visitors'],
    filters: [],
    timezone,
    live: true,
    includeImported: false,
  }, historicalInterval, chartInterval !== 'minute')

  if (realtime.isPending) {
    return (
      <div aria-label={pagesReportRealtime.loading} className="flex flex-col gap-4">
        <Skeleton className="h-8 w-40" />
        <div className="grid gap-4 lg:grid-cols-[minmax(14rem,0.7fr)_minmax(0,2fr)]">
          <Skeleton className="h-64 w-full" />
          <Skeleton className="h-64 w-full" />
        </div>
        <Skeleton className="h-80 w-full" />
      </div>
    )
  }

  if (realtime.isError || !realtime.data) {
    return <ErrorState detail={realtime.error?.detail} error={realtime.error} onRetry={() => void realtime.refetch()} />
  }

  const data = realtime.data
  const historicalRows = historical.data?.rows ?? []
  const chartPoints = chartInterval === 'minute'
    ? data.visitors_per_minute.slice(-30).map((point) => ({
        time: point.minute,
        visitors: Number(point.visitors),
        label: chartLabel(point.minute, 'minute', timezone),
      }))
    : historicalRows.map((row) => {
        const time = typeof row.time === 'string' ? row.time : ''
        return {
          time,
          visitors: numeric(row.visitors),
          label: chartLabel(time, chartInterval, timezone),
        }
      })
  const chartCopy = pagesReportRealtime.chart[chartInterval]
  const chartPending = chartInterval !== 'minute' && historical.isPending
  const chartError = chartInterval !== 'minute' && historical.isError

  return (
    <PageContainer>
      <PageHeader title={pagesReportRealtime.title} description={pagesReportRealtime.description} />

      <div className="grid min-w-0 gap-4 lg:grid-cols-[minmax(17rem,0.9fr)_minmax(0,2fr)]">
        <Card className="overflow-hidden bg-primary/[0.03]" data-testid="live-visitors-card">
          <CardHeader className="sr-only">
            <CardTitle>{pagesReportRealtime.live.title} <InfoTip label={pagesReportRealtime.live.tipLabel}>{pagesReportRealtime.live.tip}</InfoTip></CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-6">
            <div className="grid gap-6 sm:grid-cols-2 lg:grid-cols-1 2xl:grid-cols-2">
              <section className="flex flex-col gap-2" aria-labelledby="live-now-title" aria-describedby="live-now-note">
                <h2 className="flex items-center gap-2 text-sm font-medium" id="live-now-title">
                  <span className="relative flex size-2" aria-hidden="true">
                    <span className="absolute inline-flex size-full rounded-full bg-chart-1 opacity-50 motion-safe:animate-ping" />
                    <span className="relative inline-flex size-2 rounded-full bg-chart-1" />
                  </span>
                  {pagesReportRealtime.live.now}
                </h2>
                <output aria-live="off" className="text-6xl font-semibold tracking-tight tabular-nums">{fmt.number(data.active_visitors)}</output>
                {/* How "live" is counted: kept for screen readers, not printed on the page. */}
                <p className="sr-only" id="live-now-note">{en.liveAccuracy.definition} {en.liveAccuracy.exclusions}</p>
              </section>
              <section className="flex flex-col gap-2" aria-labelledby="last-thirty-title">
                <h2 className="text-sm font-medium" id="last-thirty-title">{pagesReportRealtime.live.lastThirty}</h2>
                <p className="text-sm text-muted-foreground">{pagesReportRealtime.live.visitors}</p>
                <output aria-live="off" className="text-6xl font-semibold tracking-tight tabular-nums">{fmt.number(data.visitors_last_30m)}</output>
                <p className="text-sm text-muted-foreground">{pagesReportRealtime.live.pageviews(fmt.number(data.pageviews_last_30m))}</p>
              </section>
            </div>
            <LiveStatus />
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
            <div className="grid gap-1">
              <CardTitle>{chartCopy.title}</CardTitle>
              <CardDescription>{chartCopy.description}</CardDescription>
            </div>
            <ToggleGroup
              aria-label={pagesReportRealtime.chart.intervalLabel}
              className="max-sm:h-auto max-sm:max-w-full max-sm:flex-wrap"
              onValueChange={(value) => {
                if (value === 'minute' || value === 'hour' || value === 'day') setChartInterval(value)
              }}
              type="single"
              value={chartInterval}
            >
              <ToggleGroupItem aria-label={pagesReportRealtime.chart.intervals.minute} className="max-sm:h-11 px-3" value="minute">{pagesReportRealtime.chart.intervals.minute}</ToggleGroupItem>
              <ToggleGroupItem aria-label={pagesReportRealtime.chart.intervals.hour} className="max-sm:h-11 px-3" value="hour">{pagesReportRealtime.chart.intervals.hour}</ToggleGroupItem>
              <ToggleGroupItem aria-label={pagesReportRealtime.chart.intervals.day} className="max-sm:h-11 px-3" value="day">{pagesReportRealtime.chart.intervals.day}</ToggleGroupItem>
            </ToggleGroup>
          </CardHeader>
          <CardContent className="flex min-w-0 flex-1 flex-col">
            {chartPending ? <Skeleton aria-label={chartCopy.loading} className="min-h-44 w-full flex-1" /> : null}
            {chartError ? <ErrorState detail={historical.error?.detail} error={historical.error} onRetry={() => void historical.refetch()} /> : null}
            {!chartPending && !chartError && chartPoints.every((point) => point.visitors === 0) ? (
              <p className="flex min-h-44 w-full flex-1 items-center justify-center rounded-md bg-muted/50 px-4 text-center text-sm text-muted-foreground" data-testid="realtime-empty">
                {en.uiFix.realtimeEmpty}
              </p>
            ) : null}
            {!chartPending && !chartError ? (
              <div className={chartPoints.every((point) => point.visitors === 0) ? 'sr-only' : 'relative min-h-44 w-full flex-1'} role="img" aria-label={chartCopy.label}>
                <ResponsiveContainer className="absolute inset-0" width="100%" height="100%" minWidth={0}>
                  <BarChart data={chartPoints} accessibilityLayer>
                    <XAxis dataKey="label" axisLine={false} tickLine={false} interval="preserveStartEnd" minTickGap={30} />
                    <Tooltip />
                    <Bar dataKey="visitors" fill="var(--chart-1)" radius={[3, 3, 0, 0]} />
                  </BarChart>
                </ResponsiveContainer>
              </div>
            ) : null}
          </CardContent>
        </Card>
      </div>

      <div className="grid min-w-0 grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3">
        <BreakdownCard className="xl:col-span-2" title={pagesReportRealtime.cards.topPages}><RankedList items={data.top_pages.map((item) => ({ label: item.page, value: item.visitors }))} /></BreakdownCard>
        <BreakdownCard title={pagesReportRealtime.cards.entryPages}><RankedList items={data.top_entry_pages.map((item) => ({ label: item.page, value: item.visitors }))} /></BreakdownCard>
        {/* Without sources the card would say "No activity yet" for ever. */}
        {sourcesAreKept ? <BreakdownCard title={pagesReportRealtime.cards.sources}><RankedList items={data.top_sources.map((item) => ({ label: item.source || pagesReportRealtime.activity.directSource, value: item.visitors }))} /></BreakdownCard> : null}
        <BreakdownCard title={pagesReportRealtime.cards.countries}><RankedList items={data.countries.map((item) => ({ label: countryName(item.country_code), countryCode: item.country_code, value: item.visitors }))} /></BreakdownCard>
        <BreakdownCard className={sourcesAreKept ? undefined : 'xl:col-span-2'} title={pagesReportRealtime.cards.locations}>
          <div className="grid gap-5 sm:grid-cols-2">
            <RankedPanel title={pagesReportRealtime.cards.regions}><RankedList items={data.regions.map((item) => ({ label: item.label, countryCode: item.country_code, value: item.visitors }))} /></RankedPanel>
            <RankedPanel title={pagesReportRealtime.cards.cities}><RankedList items={data.cities.map((item) => ({ label: item.label, countryCode: item.country_code, value: item.visitors }))} /></RankedPanel>
          </div>
        </BreakdownCard>
        <BreakdownCard className="xl:col-span-2" title={pagesReportRealtime.cards.technology}>
          <Tabs defaultValue="devices">
            <TabsList className="max-sm:h-auto! max-sm:max-w-full max-sm:flex-wrap max-sm:justify-start">
              <TabsTrigger value="devices">{pagesReportRealtime.cards.devices}</TabsTrigger>
              <TabsTrigger value="browsers">{pagesReportRealtime.cards.browsers}</TabsTrigger>
              <TabsTrigger className="max-sm:max-w-full max-sm:whitespace-normal" value="operating-systems">{pagesReportRealtime.cards.operatingSystems}</TabsTrigger>
            </TabsList>
            <TabsContent value="devices"><RankedList items={data.devices.map((item) => ({ label: item.label, value: item.visitors }))} /></TabsContent>
            <TabsContent value="browsers"><RankedList items={data.browsers.map((item) => ({ label: item.label, value: item.visitors }))} /></TabsContent>
            <TabsContent value="operating-systems"><RankedList items={data.operating_systems.map((item) => ({ label: item.label, value: item.visitors }))} /></TabsContent>
          </Tabs>
        </BreakdownCard>
        <BreakdownCard title={pagesReportRealtime.cards.eventsAndGoals}><RankedList items={data.events.map((item) => ({ label: item.name, value: item.count }))} empty={pagesReportRealtime.ranked.emptyEvents} /></BreakdownCard>
      </div>

      <ActivityFeed items={data.recent_activity} />
    </PageContainer>
  )
}
