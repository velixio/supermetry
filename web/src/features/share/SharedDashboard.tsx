import { useEffect, useState, type FormEvent } from 'react'
import { useMutation, useQueries, useQuery, type UseQueryResult } from '@tanstack/react-query'

import { deviceName } from '@/components/visitor/DeviceLabel'
import { Button } from '@/components/ui/button'
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { hourLabel, orderedWeekdays } from '@/features/map/trafficGrid'
import { breakdownLabel } from '@/lib/breakdown-labels'
import { metricLabel } from '@/lib/breakdown-metrics'
import { lastDay } from '@/lib/cohortStart'
import { countryLabel } from '@/lib/country'
import { fmt } from '@/lib/format'
import { en } from '@/messages/en'
import { pagesReportMap } from '@/messages/pagesReportMap'
import { pagesSitePixels } from '@/messages/pagesSitePixels'
import { ErrorState } from '@/components/ErrorState'
import { NamesGrouped } from '@/components/NamesGrouped'
import { PoweredBySupermetry } from '@/components/PoweredBySupermetry'
import { BrandLogo } from '@/components/BrandLogo'
import { OtherZone } from '@/components/TimesIn'

import {
  loadShareSummary,
  loadShareSection,
  openSharedDashboard,
  ShareProblem,
  type ShareQueryResult,
  type ShareSection,
  type ShareSummary,
} from './api'
import { hasTraffic, TrafficChart, type SharedRange } from './TrafficChart'

export { ShareProblem, type ShareSummary }

type SharedDashboardProps = {
  slug: string
  loadSummary?: (slug: string) => Promise<ShareSummary>
  openShare?: (slug: string, password: string) => Promise<void>
  loadSection?: (slug: string, section: ShareSection) => Promise<ShareQueryResult>
}

/** The heading of a section, read from the catalogue when rendering. */
function sectionLabel(section: Exclude<ShareSection, 'kpis'>): string {
  const labels: Record<Exclude<ShareSection, 'kpis'>, string> = pagesSitePixels.share.sections
  return labels[section]
}

/** The range of the dashboard in the language of the page; the server's own words are English. */
function rangeLabel({ date, date_label: english }: ShareSummary): string {
  if (date?.mode === 'rolling' && date.days) return pagesSitePixels.share.lastDays(date.days)
  if (date?.mode === 'fixed' && date.from && date.to) return `${fmt.date(date.from, 'UTC')} – ${fmt.date(date.to, 'UTC')}`
  return english
}

function columnLabel(column: string): string {
  if (column === 'weekday') return pagesReportMap.weekly.weekday
  if (column === 'hour_of_day') return pagesReportMap.weekly.hour
  return metricLabel(column)
}

/** A cell of a section. Weekdays, hours and countries come as numbers and codes. */
function cellValue(column: string, row: Record<string, unknown>): string {
  const value = row[column]
  if (column === 'goal' && typeof row.goal_name === 'string' && row.goal_name.trim()) return row.goal_name
  if (column === 'device' && typeof value === 'string' && value) return deviceName(value)
  if (column === 'source' && value === '') return breakdownLabel(column, value, false)
  if (column === 'weekday') return orderedWeekdays().find((day) => day.index === Number(value))?.name ?? displayValue(value)
  if (column === 'hour_of_day' && Number(value) >= 0 && Number(value) < 24) return hourLabel(Number(value))
  if (column === 'country' && typeof value === 'string' && value) return countryLabel(value)
  return displayValue(value)
}

function displayValue(value: unknown): string {
  if (typeof value === 'number') return fmt.number(value)
  if (typeof value === 'string') return value || pagesSitePixels.share.unknown
  return '—'
}

function SectionPanel({ section, query, range }: { section: Exclude<ShareSection, 'kpis'>; query: UseQueryResult<ShareQueryResult>; range?: SharedRange }) {
  const { data, isPending: pending, error } = query
  const t = pagesSitePixels.share
  const result = section === 'goals' && error ? undefined : data
  const columns = result?.columns.filter((column) => column !== 'goal_name') ?? []
  const rows = result?.rows ?? []
  // The server sorts all of them by size, except the days of the chart, which are never cut.
  const top = rows.slice(0, 8)
  return (
    <section className="min-w-0 rounded-lg bg-card p-4" aria-busy={pending}>
      <h2 className="text-base font-semibold">{sectionLabel(section)}</h2>
      {pending ? <Skeleton className="mt-4 h-28 w-full" /> : error && !result ? (
        // Asking again for the same range gives the same answer.
        error instanceof ShareProblem && error.availableFrom
          ? <p className="mt-3 text-sm text-muted-foreground" role="status">{error.message}</p>
          : <ErrorState onRetry={() => void query.refetch()} />
      ) : section === 'chart' && hasTraffic(rows) ? (
        <TrafficChart rows={rows} range={range} />
      ) : section !== 'chart' && rows.length ? (
        <div className="mt-3 overflow-x-auto">
          <table className="w-full text-start text-sm">
            <caption className="sr-only">{t.sectionData(sectionLabel(section))}</caption>
            <thead><tr>{columns.map((column) => <th className="pb-2 pe-4 font-medium text-muted-foreground" key={column}>{columnLabel(column)}</th>)}</tr></thead>
            <tbody>{top.map((row, index) => (
              <tr key={index}>{columns.map((column) => (
                <td className={`py-2 pe-4 tabular-nums ${column === 'goal' ? 'wrap-anywhere' : section === 'goals' ? 'whitespace-nowrap' : ''}`} key={column}>
                  {cellValue(column, row)}
                </td>
              ))}</tr>
            ))}</tbody>
          </table>
          {rows.length > top.length ? (
            <p className="mt-2 text-xs text-muted-foreground">{(result?.next_cursor ? t.topOfMore : t.topOf)(fmt.number(top.length), fmt.number(rows.length))}</p>
          ) : null}
        </div>
      ) : <p className="mt-3 text-sm text-muted-foreground">{t.noData}</p>}
      <NamesGrouped className="mt-2" report={result} />
    </section>
  )
}

const metrics = ['visitors', 'visits', 'pageviews', 'views_per_visit', 'bounce_rate', 'visit_duration', 'engagement_time'] as const

function metricValue(metric: string, value: number): string {
  if (metric === 'bounce_rate') return fmt.percent(value)
  if (metric === 'visit_duration' || metric === 'engagement_time') {
    return fmt.duration(value)
  }
  return fmt.number(value)
}

function PasswordPrompt({
  slug,
  detail,
  openShare,
  onOpened,
}: {
  slug: string
  detail: string
  openShare: (slug: string, password: string) => Promise<void>
  onOpened: () => Promise<unknown>
}) {
  const t = pagesSitePixels.share
  const [password, setPassword] = useState('')
  const mutation = useMutation({
    mutationFn: () => openShare(slug, password),
    onSuccess: onOpened,
  })
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    mutation.mutate()
  }

  return (
    <main className="grid min-h-dvh place-items-center px-6">
      <form className="w-full max-w-sm" onSubmit={submit}>
        <FieldGroup>
          <div className="flex flex-col gap-1">
            <h1 className="text-2xl font-semibold tracking-tight">{t.title}</h1>
            <p className="text-sm text-muted-foreground">{detail}</p>
          </div>
          <Field data-invalid={mutation.isError || undefined}>
            <FieldLabel htmlFor="share-password">{t.password}</FieldLabel>
            <Input
              id="share-password"
              type="password"
              autoComplete="current-password"
              value={password}
              aria-invalid={mutation.isError || undefined}
              onChange={(event) => setPassword(event.target.value)}
            />
            <FieldDescription>{t.passwordHint}</FieldDescription>
            <FieldError>
              {mutation.isError
                ? mutation.error instanceof Error
                  ? mutation.error.message
                  : t.passwordFailed
                : null}
            </FieldError>
          </Field>
          <Button type="submit" disabled={mutation.isPending || password.length === 0}>
            {mutation.isPending ? t.opening : t.open}
          </Button>
        </FieldGroup>
      </form>
    </main>
  )
}

/** Only the limit of the server is worth another try; a wrong link stays wrong. */
const retry = (_failures: number, error: Error) => error instanceof ShareProblem && error.status === 429
const waitSeconds = (error: Error) => error instanceof ShareProblem && error.retryAfter ? error.retryAfter : 60
const retryDelay = (_failures: number, error: Error) => waitSeconds(error) * 1000

/** The minutes until the last of these requests is sent again, or 0 if none of them was refused. */
function waitMinutes(queries: { isPending: boolean; isError: boolean; failureReason: Error | null }[]): number {
  return Math.max(0, ...queries.map(({ isPending, isError, failureReason }) => (isPending || isError) && failureReason && retry(0, failureReason) ? Math.ceil(waitSeconds(failureReason) / 60) : 0))
}

/** The link has ended or wants its password again. Only the summary says which. */
const linkRefused = (error: Error | null) => error instanceof ShareProblem && (error.status === 401 || error.status === 404)

export function SharedDashboard({
  slug,
  loadSummary = loadShareSummary,
  openShare = openSharedDashboard,
  loadSection = loadShareSection,
}: SharedDashboardProps) {
  const t = pagesSitePixels.share
  const summary = useQuery({
    queryKey: ['share', slug, 'summary', '7d'],
    queryFn: () => loadSummary(slug),
    retry,
    retryDelay,
  })
  const enabledSections = (summary.data?.sections ?? []).filter((section): section is Exclude<ShareSection, 'kpis'> => section !== 'kpis')
  const sectionQueries = useQueries({
    queries: enabledSections.map((section) => ({
      queryKey: ['share', slug, 'section', section],
      queryFn: () => loadSection(slug, section),
      ...(section === 'goals' ? { gcTime: 0, staleTime: 0 } : {}),
      retry,
      retryDelay,
    })),
  })

  const reloadSummary = summary.refetch
  const refused = sectionQueries.some((query) => linkRefused(query.error))
  // Once for all sections, and not again while they stay refused.
  useEffect(() => {
    if (refused) void reloadSummary({ cancelRefetch: false })
  }, [refused, reloadSummary])
  const activityFrom = lastDay([summary.data?.data, ...sectionQueries.map((query) => query.data)].map((answer) => answer?.meta?.cohort_available_from))

  useEffect(() => {
    const root = document.documentElement
    const wasDark = root.classList.contains('dark')
    const preferred = window.matchMedia?.('(prefers-color-scheme: dark)')
    const applyTheme = () => {
      if (summary.data?.theme === 'dark') root.classList.add('dark')
      if (summary.data?.theme === 'light') root.classList.remove('dark')
      if (summary.data?.theme === 'system') root.classList.toggle('dark', preferred?.matches ?? wasDark)
    }
    applyTheme()
    preferred?.addEventListener('change', applyTheme)
    return () => {
      preferred?.removeEventListener('change', applyTheme)
      root.classList.toggle('dark', wasDark)
    }
  }, [summary.data?.theme])

  const pageWait = waitMinutes([summary]), sectionsWait = waitMinutes(sectionQueries)
  if (summary.isError && !pageWait) {
    if (
      summary.error instanceof ShareProblem &&
      summary.error.type === 'share-password-required'
    ) {
      return (
        <PasswordPrompt
          slug={slug}
          detail={summary.error.message}
          openShare={openShare}
          onOpened={() => Promise.all([summary.refetch(), ...sectionQueries.filter((query) => query.isError).map((query) => query.refetch())])}
        />
      )
    }
    // The link works, only its range or filter needs visits that are gone.
    if (summary.error instanceof ShareProblem && summary.error.availableFrom) {
      return (
        <main className="grid min-h-dvh place-items-center px-6">
          <div className="max-w-md">
            <h1 className="text-2xl font-semibold tracking-tight">{t.title}</h1>
            <p role="status" className="mt-2 text-sm text-muted-foreground">{summary.error.message}</p>
          </div>
        </main>
      )
    }
    return (
      <main className="grid min-h-dvh place-items-center px-6">
        <div className="max-w-md">
          <h1 className="text-2xl font-semibold tracking-tight">{t.unavailableTitle}</h1>
          <p role="alert" className="mt-2 text-sm text-muted-foreground">
            {t.unavailable}
          </p>
        </div>
      </main>
    )
  }

  if (pageWait) {
    return (
      <main className="grid min-h-dvh place-items-center px-6">
        <div className="max-w-md">
          <h1 className="text-2xl font-semibold tracking-tight">{t.tooManyTitle}</h1>
          <p role="alert" className="mt-2 text-sm text-muted-foreground">{t.tooManyPage(pageWait)}</p>
        </div>
      </main>
    )
  }

  return (
    <main className={`mx-auto flex min-h-dvh w-full max-w-6xl flex-col gap-8 px-4 py-8 sm:px-6 ${summary.data?.transparent_background ? 'bg-transparent' : 'bg-background'}`}>
      <header className="flex items-end justify-between gap-4">
        <div className="flex flex-col items-start gap-1">
          <BrandLogo className="h-6 w-auto" />
          <h1 className="text-2xl font-semibold tracking-tight">{t.title}</h1>
        </div>
        <div className="flex min-w-0 flex-col gap-1 text-end wrap-anywhere">
          <p className="text-sm text-muted-foreground">{summary.data ? rangeLabel(summary.data) : t.loadingRange}</p>
          {summary.data?.timezone ? <OtherZone timeZone={summary.data.timezone} /> : null}
        </div>
      </header>
      {activityFrom ? <p className="text-xs text-muted-foreground" role="status">{t.activityFrom(fmt.date(activityFrom, 'UTC'))}</p> : null}
      {summary.data?.sections.includes('kpis') || summary.isPending ? <section
        aria-busy={summary.isPending}
        aria-label={t.summaryLabel}
        className="grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-7"
      >
        {metrics.map((metric) => (
          <div key={metric} className="flex min-w-0 flex-col gap-1 px-3 py-4">
            <span className="truncate text-xs text-muted-foreground">{t.metrics[metric]}</span>
            {summary.isPending ? (
              <Skeleton className="h-7 w-16" />
            ) : (
              <span className="text-lg font-semibold tabular-nums">
                {metricValue(metric, summary.data?.data.totals[metric] ?? 0)}
              </span>
            )}
          </div>
        ))}
      </section> : null}
      {/* One note for all sections. It is always there, so that a screen reader reads out what comes into it. */}
      <p role="status" className="text-sm text-muted-foreground empty:-mt-8">{sectionsWait ? t.tooManySections(sectionsWait) : null}</p>
      {enabledSections.length ? (
        <div className="grid min-w-0 gap-4 md:grid-cols-2">
          {enabledSections.map((section, index) => (
            <SectionPanel key={section} section={section} range={summary.data} query={sectionQueries[index]!} />
          ))}
        </div>
      ) : null}
      <footer className="text-xs text-muted-foreground">
        <PoweredBySupermetry className="hover:text-foreground" />
      </footer>
    </main>
  )
}
