import { useMemo, useState } from 'react'
import { CalendarDaysIcon, ChevronLeftIcon, ChevronRightIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { cn } from '@/lib/utils'
import { en } from '@/messages/en'
import { dashboardView } from '@/messages/dashboardView'
import { compareValues, periodValues, resolveRange, type Compare, type DashboardSearch, type Period } from '../lib/search'
import { activeLocale, weekStart } from '@/lib/i18n/intl'
import { interpolate } from '@/lib/i18n'
import { shellDashboard } from '@/messages/shellDashboard'

export type DatePickerLabels = {
  period: string
  periods: Record<Period, string>
  from: string
  to: string
  compare: string
  comparisons: Record<Compare, string>
}

type DatePickerProps = {
  search: DashboardSearch
  /** The project's time zone: it decides which day is today, the last one that can be chosen. */
  timezone: string
  /** The resolved range. With it the date button reads "Last 30 days · Oct 20 – Nov 18". */
  dateRange?: { from: string; to: string }
  labels: DatePickerLabels
  onChange: (search: DashboardSearch) => void
  /** Only for a page that uses the comparison and does not show the control elsewhere. */
  showCompare?: boolean
  /** In a narrow app header (see HeaderFilters) the button shows only the period, or only the days of a custom one. */
  shorten?: boolean
}

function dateValue(value?: string): Date | undefined {
  return value ? new Date(`${value}T12:00:00Z`) : undefined
}

function isoDay(value: Date): string {
  return value.toISOString().slice(0, 10)
}

/** Both dates, with the year only when the range does not stay inside one year. */
export function formatRange(from: string, to: string): string {
  const sameYear = from.slice(0, 4) === to.slice(0, 4)
  const format = new Intl.DateTimeFormat(activeLocale(), sameYear ? { month: 'short', day: 'numeric', timeZone: 'UTC' } : { month: 'short', day: 'numeric', year: 'numeric', timeZone: 'UTC' })
  return `${format.format(dateValue(from))} – ${format.format(dateValue(to))}`
}

export function rangeLabel(search: DashboardSearch, labels: DatePickerLabels, dateRange?: { from: string; to: string }): string {
  if (search.period !== 'custom') {
    return dateRange ? dashboardView.dateButton(labels.periods[search.period], formatRange(dateRange.from, dateRange.to)) : labels.periods[search.period]
  }
  // Half a range counts for nothing on the page either.
  if (!search.from || !search.to) return labels.periods.custom
  const format = new Intl.DateTimeFormat(activeLocale(), { month: 'short', day: 'numeric', year: 'numeric', timeZone: 'UTC' })
  const from = format.format(dateValue(search.from))
  return `${from} – ${format.format(dateValue(search.to))}`
}

/** Short weekday names in the locale's own week order, starting on its first day. */
function weekdayNames(): string[] {
  const names = new Intl.DateTimeFormat(activeLocale(), { weekday: 'short', timeZone: 'UTC' })
  return Array.from({ length: 7 }, (_, index) => names.format(new Date(Date.UTC(2024, 0, 7 + ((weekStart() + index) % 7)))))
}

function monthDays(month: Date): Date[] {
  const first = new Date(Date.UTC(month.getUTCFullYear(), month.getUTCMonth(), 1))
  const start = new Date(first)
  start.setUTCDate(1 - ((first.getUTCDay() - weekStart() + 7) % 7))
  return Array.from({ length: 42 }, (_, index) => {
    const day = new Date(start)
    day.setUTCDate(start.getUTCDate() + index)
    return day
  })
}

export function DatePicker({ search, timezone, dateRange, labels, onChange, showCompare = false, shorten = false }: DatePickerProps) {
  const now = new Date()
  const today = resolveRange('today', timezone, now).to
  const range = dateRange ?? resolveRange(search.period, timezone, now, search.from, search.to)
  const initial = search.period === 'custom' ? range.from : range.to
  const [browsedMonth, setMonth] = useState<Date>()
  const month = useMemo(() => browsedMonth ?? dateValue(initial)!, [browsedMonth, initial])
  // The first day of a new range. The page changes only when the last day is chosen too.
  const [draftFrom, setDraftFrom] = useState<string>()
  const days = useMemo(() => monthDays(month), [month])
  const selectedFrom = draftFrom ?? range.from
  const selectedTo = draftFrom ? undefined : range.to
  const monthName = new Intl.DateTimeFormat(activeLocale(), { month: 'long', year: 'numeric', timeZone: 'UTC' }).format(month)
  const fullDay = new Intl.DateTimeFormat(activeLocale(), { month: 'long', day: 'numeric', year: 'numeric', timeZone: 'UTC' })

  const selectDay = (day: Date) => {
    const value = isoDay(day)
    if (!draftFrom || value < draftFrom) {
      setDraftFrom(value)
      return
    }
    setDraftFrom(undefined)
    onChange({ ...search, period: 'custom', from: draftFrom, to: value })
  }
  const resetCalendar = () => {
    setDraftFrom(undefined)
    setMonth(undefined)
  }
  const selectPeriod = (period: Period) => {
    resetCalendar()
    // "Custom" starts from the days on the page, so that the button and the numbers stay the same.
    onChange(period === 'custom' ? { ...search, period, ...range } : { ...search, period, from: undefined, to: undefined })
  }

  return (
    // The margin and the padding give the focus ring room; without the 0.5rem they would take 8px from the date.
    <div className="-m-1 flex max-w-[calc(100%+0.5rem)] min-w-0 items-center gap-2 overflow-x-auto p-1 [&>*]:shrink-0">
      <Popover onOpenChange={(open) => { if (!open) resetCalendar() }}>
        <PopoverTrigger asChild>
          <Button aria-label={`${en.polish.chooseRange}: ${rangeLabel(search, labels, dateRange)}`} className={cn('max-sm:min-h-11 justify-start', shorten && '@min-[1px]/filters:min-w-0 @min-[1px]/filters:shrink!')} size="sm" title={shorten ? rangeLabel(search, labels, dateRange) : undefined} type="button" variant="ghost">
            <CalendarDaysIcon data-icon="inline-start" />
            {shorten ? <>
              <span className="truncate @max-[40rem]/filters:hidden">{rangeLabel(search, labels, dateRange)}</span>
              <span className="hidden truncate @max-[40rem]/filters:block">{search.period === 'custom' && search.from && search.to ? formatRange(search.from, search.to) : labels.periods[search.period]}</span>
            </> : rangeLabel(search, labels, dateRange)}
          </Button>
        </PopoverTrigger>
        <PopoverContent aria-label={en.polish.chooseRange} className="w-[min(22rem,calc(100vw-2rem))]" align="end">
          <div className="flex flex-col gap-4">
            <div className="flex flex-col gap-1">
              <h2 className="font-medium">{labels.period}</h2>
              <p className="text-sm text-muted-foreground">{en.polish.chooseRangeDescription}</p>
            </div>
            <Select value={search.period} onValueChange={(value) => selectPeriod(value as Period)}>
              <SelectTrigger aria-label={en.polish.preset} className="max-sm:min-h-11 w-full"><SelectValue /></SelectTrigger>
              <SelectContent><SelectGroup>{periodValues.map((period) => <SelectItem key={period} value={period}>{labels.periods[period]}</SelectItem>)}</SelectGroup></SelectContent>
            </Select>
            <div>
              <div className="mb-2 flex items-center justify-between">
                <Button aria-label={en.polish.previousMonth} className="max-sm:size-11" size="icon" type="button" variant="ghost" onClick={() => setMonth(new Date(Date.UTC(month.getUTCFullYear(), month.getUTCMonth() - 1, 1)))}><ChevronLeftIcon /></Button>
                <p aria-live="polite" className="text-sm font-medium">{monthName}</p>
                <Button aria-label={en.polish.nextMonth} className="max-sm:size-11" size="icon" type="button" variant="ghost" onClick={() => setMonth(new Date(Date.UTC(month.getUTCFullYear(), month.getUTCMonth() + 1, 1)))}><ChevronRightIcon /></Button>
              </div>
              <div aria-label={monthName} className="grid grid-cols-7" role="grid">
                {weekdayNames().map((weekday) => <span key={weekday} className="py-1 text-center text-xs text-muted-foreground" role="columnheader">{weekday}</span>)}
                {days.map((day) => {
                  const value = isoDay(day)
                  const outside = day.getUTCMonth() !== month.getUTCMonth()
                  const inRange = Boolean(selectedFrom && selectedTo && value >= selectedFrom && value <= selectedTo)
                  const endpoint = value === selectedFrom || value === selectedTo
                  return <Button
                    key={value}
                    aria-label={interpolate(shellDashboard.datePicker.chooseDay, { day: fullDay.format(day) })}
                    aria-pressed={endpoint}
                    disabled={value > today}
                    className={cn('max-sm:size-11 p-0 tabular-nums', outside ? 'text-muted-foreground opacity-50' : null, inRange ? 'bg-muted' : null)}
                    size="icon"
                    type="button"
                    variant={endpoint ? 'default' : 'ghost'}
                    onClick={() => selectDay(day)}
                  >{day.getUTCDate()}</Button>
                })}
              </div>
              {/* Always mounted, so that screen readers hear the change. */}
              <p className="min-h-5 pt-2 text-sm text-muted-foreground" role="status">{draftFrom ? `${fullDay.format(dateValue(draftFrom))} – ${en.polish.selectEnd}` : ''}</p>
            </div>
          </div>
        </PopoverContent>
      </Popover>
      {showCompare ? <CompareSelect labels={labels} value={search.compare} onChange={(compare) => onChange({ ...search, compare })} /> : null}
    </div>
  )
}

/** The comparison overlay choice. The dashboard shows it on the chart it changes; other pages keep it beside the dates. */
export function CompareSelect({ labels, value, onChange, size, className }: {
  labels: Pick<DatePickerProps['labels'], 'compare' | 'comparisons'>
  value: Compare
  onChange: (compare: Compare) => void
  size?: 'sm' | 'default'
  className?: string
}) {
  return (
    <Select value={value} onValueChange={(next) => onChange(next as Compare)}>
      <SelectTrigger aria-label={labels.compare} className={className ?? 'max-sm:min-h-11 min-w-44'} data-testid="compare-control" size={size}>
        <SelectValue>{`${labels.compare}: ${labels.comparisons[value]}`}</SelectValue>
      </SelectTrigger>
      <SelectContent><SelectGroup>{compareValues.map((compare) => <SelectItem key={compare} value={compare}>{labels.comparisons[compare]}</SelectItem>)}</SelectGroup></SelectContent>
    </Select>
  )
}
