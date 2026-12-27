import { useEffect, useState, type ReactNode } from 'react'
import { ArrowDownIcon, ArrowUpIcon, ChevronDownIcon, ChevronUpIcon, MinusIcon } from 'lucide-react'

import { ErrorState } from './ErrorState'
import { Button } from '@/components/ui/button'
import { activeLocale } from '@/lib/i18n/intl'
import { rangeLengthDays } from '@/lib/chart'
import { dashboardView } from '@/messages/dashboardView'

import { fmt } from '../lib/format'
import { resolveRange, type Compare } from '../lib/search'
import { useStats, type StatsQuery } from '../lib/stats'

export const statMetrics = [
  'visitors',
  'visits',
  'pageviews',
  'views_per_visit',
  'bounce_rate',
  'visit_duration',
  'engagement_time',
] as const satisfies readonly StatsQuery['metrics'][number][]

type Metric = Exclude<StatsQuery['metrics'][number], 'exit_rate' | 'time_on_page'>
export type StatMetric = (typeof statMetrics)[number]
export const isRevenueMetric = (value: string) => value === 'total_revenue' || value === 'average_revenue'
export const isStatMetric = (value: string): value is StatMetric => (statMetrics as readonly string[]).includes(value)

type StatsStripProps = {
  query: StatsQuery
  compare: Compare
  /** The metric the chart shows; its card is marked as pressed. */
  selected?: string
  /** Without a handler the tiles are plain read-only figures. */
  onSelectMetric?: (metric: StatMetric) => void
  revenueCurrency?: string
  metrics?: readonly Metric[]
  /** `tabs` joins the figures into one strip that heads the chart below it (the dashboard); `cards` are separate tiles (widgets). */
  variant?: 'cards' | 'tabs'
  /** Tabs only: a line of prose (the dashboard summary) in the block's footer, between the toggle and the reference. */
  footnote?: ReactNode
}

function dateAtUTC(value: string): Date {
  return new Date(`${value}T00:00:00Z`)
}

function dateString(value: Date): string {
  return value.toISOString().slice(0, 10)
}

function shiftDays(value: string, days: number): string {
  const date = dateAtUTC(value)
  date.setUTCDate(date.getUTCDate() + days)
  return dateString(date)
}

function previousYear(value: string): string {
  const date = dateAtUTC(value)
  const month = date.getUTCMonth()
  date.setUTCFullYear(date.getUTCFullYear() - 1)
  if (date.getUTCMonth() !== month) date.setUTCDate(0)
  return dateString(date)
}

function comparisonRange(
  range: StatsQuery['dateRange'],
  compare: Compare,
): StatsQuery['dateRange'] {
  if (compare === 'off') return range
  if (compare === 'previous_year') {
    return { from: previousYear(range.from), to: previousYear(range.to) }
  }
  const days =
    Math.round(
      (dateAtUTC(range.to).getTime() - dateAtUTC(range.from).getTime()) /
        86_400_000,
    ) + 1
  return {
    from: shiftDays(range.from, -days),
    to: shiftDays(range.to, -days),
  }
}

function metricLabel(metric: Metric): string {
  return dashboardView.kpi.labels[metric] ?? metric
}

export function metricValue(metric: Metric, value: number, currency?: string): string {
  if (metric === 'engagement_time' && value <= 0) return '—'
  if (isRevenueMetric(metric)) {
    return currency ? new Intl.NumberFormat(activeLocale(), { style: 'currency', currency }).format(value) : fmt.full(value)
  }
  if (metric === 'bounce_rate' || metric === 'scroll_depth' || metric === 'conversion_rate') return fmt.percent(value)
  if (metric === 'visit_duration' || metric === 'engagement_time') {
    return fmt.duration(value)
  }
  return fmt.number(value)
}

/** Change from the previous value as a percentage; undefined when there is nothing to compare against. */
export function deltaValue(current: number, previous: number): number | undefined {
  if (!Number.isFinite(current) || !Number.isFinite(previous) || previous === 0) return undefined
  return ((current - previous) / Math.abs(previous)) * 100
}

/** Signed percentage for a delta: "+12%", "−4%", "0%". Uses a true minus sign. */
export function formatDelta(value: number): string {
  const text = fmt.percent(Math.abs(value))
  if (value > 0) return `+${text}`
  if (value < 0) return `\u2212${text}`
  return text
}

/** Changes smaller than this (in percent) are noise and are not coloured good or bad. */
export const NEUTRAL_DELTA = 1

/** A rising bounce rate is bad; every other card metric is good when it rises. Changes under 1% are neutral. */
export function deltaTrend(metric: Metric, value: number | undefined): 'good' | 'bad' | 'neutral' {
  if (value === undefined || Math.abs(value) < NEUTRAL_DELTA) return 'neutral'
  return (metric === 'bounce_rate' ? value < 0 : value > 0) ? 'good' : 'bad'
}

/** The wording after "vs": the previous period of the same length, or the same dates a year earlier. */
export function referenceLabel(range: StatsQuery['dateRange'], compare: Compare, until?: string): string {
  const t = dashboardView.kpi
  const days = rangeLengthDays(range.from, range.to)
  if (compare === 'previous_year') return until ? t.vsPreviousYearUntil(until) : t.vsPreviousYear
  if (!until) return t.vsPrevious(days)
  return days === 1 ? t.vsYesterdayUntil(until) : t.vsPreviousUntil(days, until)
}

function Delta({ metric, value, reference }: { metric: Metric; value?: number; reference: string }) {
  const trend = deltaTrend(metric, value)
  if (value === undefined || trend === 'neutral') {
    return (
      <span dir="ltr" className="flex items-center gap-1 text-xs text-muted-foreground tabular-nums" data-trend="neutral" title={reference}>
        {value === undefined ? null : <MinusIcon aria-hidden="true" className="size-3" />}
        {value === undefined ? '\u2014' : formatDelta(value)}
      </span>
    )
  }
  const Arrow = value > 0 ? ArrowUpIcon : ArrowDownIcon
  return (
    // dir="ltr": the arrow and signed number read left to right in every language, Arabic included.
    <span
      dir="ltr"
      className={`flex items-center gap-1 text-xs font-medium tabular-nums ${trend === 'good' ? 'text-success' : 'text-destructive'}`}
      data-trend={trend}
      title={reference}
    >
      <Arrow aria-hidden="true" className="size-3" />
      {formatDelta(value)}
    </span>
  )
}

/**
 * The spoken form of a card: label, value and, when there is something to compare, direction and size of the change.
 * It starts with the exact text the card shows (label, value, signed change), so the accessible name contains the
 * visible text (WCAG 2.5.3, axe label-content-name-mismatch).
 */
export function cardAriaLabel(metric: Metric, valueText: string, delta: number | undefined, reference: string, missing = dashboardView.kpi.deltaNone): string {
  const t = dashboardView.kpi
  const label = metricLabel(metric)
  if (delta === undefined) return t.ariaFlat(label, `${valueText} \u2014`, missing)
  if (delta === 0) return t.ariaFlat(label, `${valueText} ${formatDelta(0)}`, `${t.deltaUnchanged} ${reference}`)
  return t.ariaDelta(label, `${valueText} ${formatDelta(delta)}`, delta > 0 ? t.up : t.down, fmt.percent(Math.abs(delta)), reference)
}

type StripStats = {
  current: ReturnType<typeof useStats>
  /** The totals to compare with, when there are any. */
  previous?: Record<string, number>
  comparisonLoading: boolean
  /** The figures are there, but not the ones to compare them with. */
  comparisonFailed: boolean
  /** The time of day up to which the last day of the comparison counts, while the last day of the range is running. */
  until?: string
  /** The range is just today and there is nothing to compare a part of a day with. */
  dayOpen: boolean
  reference: 'previous_year' | 'previous_period'
}

/**
 * The figures behind the strip: the period itself and the one it is compared with. The change is always computed: with
 * comparison off the previous period is still requested, but not drawn on the chart. The dashboard summary uses the
 * same hook, so both share the cached answers.
 *
 * A range that ends today is compared up to the same time of day. Without the hours of that day (they expire with the
 * raw data) a longer range is compared with whole days instead, and today alone is not compared. The same holds for
 * revenue, which the API does not compare up to a time of day.
 *
 * The figures have a request of their own: the comparison reads raw data, which can take long or fail.
 */
export function useStripStats(query: StatsQuery, compare: Compare, metrics: readonly Metric[] = statMetrics): StripStats {
  const reference = compare === 'previous_year' ? 'previous_year' : 'previous_period'
  const today = resolveRange('today', query.timezone || 'UTC', new Date()).to
  const running = query.dateRange.to === today
  const onlyToday = running && query.dateRange.from === today
  const wholeQuery: StatsQuery = { ...query, metrics: [...metrics], dimensions: undefined, compare: undefined }
  const current = useStats(wholeQuery)
  // Where a query is not needed, the one for the figures stands in: the same query again costs no request.
  const byTime = running && !metrics.some(isRevenueMetric)
  const untilNow = useStats(byTime ? { ...wholeQuery, compare: reference, compareUntilNow: true } : wholeQuery)
  const cut = byTime ? untilNow.data?.comparison : undefined
  const noHours = running && (!byTime || untilNow.data !== undefined) && !cut
  const wholeDays = !running || (noHours && !onlyToday)
  const whole = useStats(wholeDays ? { ...wholeQuery, dateRange: comparisonRange(query.dateRange, reference) } : wholeQuery)
  const comparison = wholeDays ? whole : untilNow
  return {
    current,
    previous: wholeDays ? whole.data?.totals : cut?.totals,
    comparisonLoading: comparison.isLoading,
    comparisonFailed: comparison.isError && comparison.data === undefined,
    until: cut?.until ? fmt.time(cut.until, query.timezone || 'UTC') : undefined,
    dayOpen: onlyToday && noHours,
    reference,
  }
}

const primaryMetrics: readonly Metric[] = ['visitors', 'visits', 'pageviews', 'bounce_rate', 'visit_duration']
const secondaryMetrics: readonly Metric[] = ['views_per_visit', 'engagement_time']

export function StatsStrip({
  query,
  compare,
  selected,
  onSelectMetric,
  metrics: shownMetrics,
  revenueCurrency,
  variant = 'cards',
  footnote,
}: StatsStripProps) {
  const tabs = variant === 'tabs'
  const selectedSecondary = selected !== undefined && (secondaryMetrics as readonly string[]).includes(selected)
  const [expanded, setExpanded] = useState(selectedSecondary)
  useEffect(() => {
    if (selectedSecondary) setExpanded(true)
  }, [selectedSecondary])
  const { current, previous, comparisonLoading, comparisonFailed, until, dayOpen, reference } = useStripStats(query, compare, shownMetrics)
  const importedIncluded = current.data?.meta.imported_included
  if (current.isError) {
    return <ErrorState detail={current.error?.detail} onRetry={() => void current.refetch()} />
  }
  // Why there is no change to show. While the comparison loads there is nothing to say yet.
  const missing = comparisonFailed ? dashboardView.kpi.comparisonFailed : dayOpen ? dashboardView.kpi.dayOpen : undefined
  const referenceText = missing ?? referenceLabel(query.dateRange, reference, until)

  const card = (metric: Metric) => {
    const primary = primaryMetrics.includes(metric)
    const value = current.data?.totals[metric] ?? 0
    const valueText = current.isLoading ? '\u2014' : metricValue(metric, value, revenueCurrency)
    const delta = previous && current.data ? deltaValue(value, previous[metric] ?? 0) : undefined
    const isSelected = selected === metric
    const className = tabs
      ? 'relative flex h-full min-w-0 flex-col items-start gap-1 px-4 py-3 text-start text-card-foreground'
      : 'flex h-full min-w-0 flex-col items-start gap-2 rounded-lg bg-card p-4 text-start text-card-foreground'
    const content = (
      <>
        <span className={`w-full truncate text-muted-foreground ${tabs ? 'text-xs font-medium' : 'text-sm'}`}>{metricLabel(metric)}</span>
        {/* Whitespace text nodes keep the parts apart for assistive-tech text matching; the flex layout does not render them. */}
        {' '}
        <span className="text-2xl font-semibold leading-none tabular-nums">{valueText}</span>
        {' '}
        {comparisonLoading ? <span className="h-4" aria-hidden="true" /> : <Delta metric={metric} value={delta} reference={referenceText} />}
      </>
    )
    if (!onSelectMetric || !isStatMetric(metric)) {
      return <div key={metric} className={className} data-priority={primary ? 'primary' : 'secondary'}>{content}</div>
    }
    return (
      <button
        key={metric}
        aria-label={comparisonLoading ? `${metricLabel(metric)} ${valueText}` : cardAriaLabel(metric, valueText, delta, referenceText, missing)}
        aria-pressed={isSelected}
        className={tabs
                    ? `${className} outline-none transition-colors hover:bg-accent/40 focus-visible:z-10 focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:ring-inset aria-pressed:bg-accent/60`
          : `${className} outline-none transition-colors hover:bg-accent/40 focus-visible:ring-[3px] focus-visible:ring-ring/50 aria-pressed:bg-accent/60`}
        data-priority={primary ? 'primary' : 'secondary'}
        type="button"
        onClick={() => onSelectMetric(metric)}
      >
        {content}
      </button>
    )
  }

  const shown = shownMetrics ?? primaryMetrics
  const more = shownMetrics ? [] : secondaryMetrics
  const grid = tabs
    ? 'grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-5'
    : 'grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5'
  const toggle = more.length > 0 ? (
    <Button
      aria-controls="dashboard-more-metrics"
      aria-expanded={expanded}
      className={tabs ? 'h-7 px-2 text-xs text-muted-foreground' : 'self-start'}
      size="sm"
      type="button"
      variant="ghost"
      onClick={() => setExpanded(!expanded)}
    >
      {expanded ? <ChevronUpIcon data-icon="inline-start" /> : <ChevronDownIcon data-icon="inline-start" />}
      {expanded ? dashboardView.kpi.fewerMetrics : dashboardView.kpi.moreMetrics}
    </Button>
  ) : null
  const moreGrid = more.length > 0
    ? <section className={grid} hidden={!expanded} id="dashboard-more-metrics">{expanded ? more.map(card) : null}</section>
    : null

  if (tabs) {
    return (
      <div aria-label={dashboardView.kpi.groupLabel} className="flex flex-col" role="group">
        <div className="overflow-hidden">
          <section aria-busy={current.isLoading || comparisonLoading} className={grid}>
            {shown.map(card)}
          </section>
        </div>
        {moreGrid ? <div className="overflow-hidden">{moreGrid}</div> : null}
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-2 py-1 [&>button]:shrink-0">
          {toggle}
          {footnote ?? <span className="flex-1" />}
          <span className="flex shrink-0 items-center gap-2 px-2 text-xs text-muted-foreground" data-testid="kpi-reference">
            {importedIncluded ? <span className="rounded-sm bg-muted px-2 py-0.5">{dashboardView.importedChip}</span> : null}
            {comparisonLoading ? null : missing ?? dashboardView.kpi.changesVs(referenceText)}
          </span>
        </div>
      </div>
    )
  }

  return (
    <div aria-label={dashboardView.kpi.groupLabel} className="flex flex-col gap-3" role="group">
      {importedIncluded ? (
        <p className="self-start rounded-sm bg-muted px-2 py-0.5 text-xs text-muted-foreground">{dashboardView.importedChip}</p>
      ) : null}
      <section aria-busy={current.isLoading || comparisonLoading} className={grid}>
        {shown.map(card)}
      </section>
      {missing && !comparisonLoading ? <p className="text-xs text-muted-foreground" data-testid="kpi-reference">{missing}</p> : null}
      {toggle}
      {moreGrid}
    </div>
  )
}
