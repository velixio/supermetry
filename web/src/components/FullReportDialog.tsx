import { useEffect, useId, useMemo, useRef, useState, type RefObject } from 'react'
import { ArrowDownIcon, ArrowUpIcon, DownloadIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { api } from '@/lib/api'
import { apiProblem } from '@/lib/apiProblem'
import { useCapability } from '@/lib/authorization'
import { breakdownLabel } from '@/lib/breakdown-labels'
import { formatBreakdownMetric, metricLabel } from '@/lib/breakdown-metrics'
import { useGoalName } from '@/features/goals/goalNames'
import { useSourcesKept } from '@/lib/sources-kept'
import { countryLabel } from '@/lib/country'
import { downloadStatsCSV, queryBody } from '@/lib/csv'
import { fmt } from '@/lib/format'
import { useStats, type StatsQuery } from '@/lib/stats'
import { focusIsFree } from '@/lib/useLoadMore'
import { fullReport as t } from '@/messages/fullReport'

import { EmptyState } from './EmptyState'
import { ErrorState } from './ErrorState'
import { downloadStatsJSON } from './fullReportExport'
import { NamesGrouped } from './NamesGrouped'
import { shell } from '@/messages/shell'
import { shellDashboard } from '@/messages/shellDashboard'

type Row = Record<string, unknown>

export type FullReportDialogProps = {
  dimension: string
  query: StatsQuery
  title: string
  revenueCurrency?: string
  allowSearch?: boolean
  onClose: () => void
  returnFocusRef?: RefObject<HTMLElement | null>
}

function rowLabel(dimension: string, row: Row, sourcesAreKept: boolean, goalName: (id: string) => string): string {
  const raw = String(row[dimension] ?? '')
  if (raw === '') return shell.unknown
  if (dimension === 'goal') return goalName(raw)
  if (dimension === 'channel') return breakdownLabel(dimension, raw, sourcesAreKept)
  return dimension === 'country' ? countryLabel(raw) : raw
}

export function FullReportDialog({ dimension, query, title, revenueCurrency, allowSearch = true, onClose, returnFocusRef }: FullReportDialogProps) {
  const canExport = useCapability('data.export')
  const noteId = useId()
  const sourcesAreKept = useSourcesKept()
  const goalName = useGoalName(query.siteId, dimension === 'goal')
  const metrics = query.metrics.filter((metric) => metric !== 'pageviews')
  const sortMetric = query.metrics[0] ?? 'visitors'
  const [search, setSearch] = useState('')
  const [sort, setSort] = useState<{ column: string; desc: boolean }>({ column: sortMetric, desc: true })
  const [extra, setExtra] = useState<Row[]>([])
  const [cursor, setCursor] = useState<string | null | undefined>(undefined)
  const [loadingMore, setLoadingMore] = useState(false)
  const [loadMoreFailed, setLoadMoreFailed] = useState(false)
  const region = useRef<HTMLDivElement>(null)
  const body = useRef<HTMLTableSectionElement>(null)
  // The rows of a page that has just arrived. The first one shown takes the focus, as the button may be gone.
  const arrived = useRef<{ rows: Row[]; atPress: Element | null } | null>(null)
  const [chosen, setChosen] = useState<string[]>([dimension, ...metrics])
  const [busy, setBusy] = useState<'csv' | 'json' | null>(null)
  const [status, setStatus] = useState<{ ok: boolean; text: string }>()

  const reportQuery = useMemo<StatsQuery>(() => ({
    ...query,
    compare: undefined, // not shown, see BreakdownCard
    dimensions: dimension === 'region' || dimension === 'city' ? [dimension, 'country'] : [dimension],
    orderBy: [{ column: sortMetric, direction: 'desc' }],
    limit: 1000,
    cursor: undefined,
  }), [dimension, query, sortMetric])
  const result = useStats(reportQuery)
  const nextCursor = cursor === undefined ? result.data?.next_cursor ?? null : cursor
  const loaded = useMemo<Row[]>(() => [...((result.data?.rows ?? []) as Row[]), ...extra], [result.data?.rows, extra])

  const rows = useMemo(() => {
    const needle = allowSearch ? search.trim().toLowerCase() : ''
    const shown = needle ? loaded.filter((row) => rowLabel(dimension, row, sourcesAreKept, goalName).toLowerCase().includes(needle) || String(row[dimension] ?? '').toLowerCase().includes(needle)) : loaded
    const direction = sort.desc ? -1 : 1
    return [...shown].sort((a, b) => {
      if (sort.column === dimension) return direction * rowLabel(dimension, a, sourcesAreKept, goalName).localeCompare(rowLabel(dimension, b, sourcesAreKept, goalName))
      return direction * (Number(a[sort.column] ?? 0) - Number(b[sort.column] ?? 0))
    })
  }, [allowSearch, dimension, goalName, loaded, search, sort, sourcesAreKept])

  useEffect(() => {
    if (!arrived.current) return
    const { rows: added, atPress } = arrived.current
    arrived.current = null
    if (!focusIsFree(atPress, region.current)) return
    const first = rows.findIndex((row) => added.includes(row))
    // None of them matches the search: the focus stays on the button or, without one, goes to the table.
    if (first >= 0) (body.current?.children[first] as HTMLElement | undefined)?.focus()
    else if (!nextCursor) region.current?.focus()
  }, [rows, nextCursor])

  const loadMore = async () => {
    if (!nextCursor || loadingMore) return
    const atPress = document.activeElement
    setLoadingMore(true)
    setLoadMoreFailed(false)
    setStatus(undefined)
    try {
      const { data, error, response } = await api.POST('/api/private/query', { body: queryBody({ ...reportQuery, cursor: nextCursor }) })
      if (error || !data || typeof data === 'string') throw apiProblem(response, error, 'empty response')
      const added = (data.rows ?? []) as Row[]
      arrived.current = { rows: added, atPress }
      setExtra((previous) => [...previous, ...added])
      setCursor(data.next_cursor ?? null)
    } catch {
      setLoadMoreFailed(true)
    } finally {
      setLoadingMore(false)
    }
  }

  const exportColumns = chosen.filter((column) => column === dimension || metrics.includes(column as never))
  const exportMetrics = exportColumns.filter((column) => column !== dimension)
  const run = async (kind: 'csv' | 'json') => {
    if (!canExport) return
    if (exportColumns.length === 0) {
      setStatus({ ok: false, text: t.needOneColumn })
      return
    }
    setBusy(kind)
    setStatus(undefined)
    try {
      const exportQuery = { ...reportQuery, compare: query.compare, metrics: (exportMetrics.length > 0 ? exportMetrics : [sortMetric]) as StatsQuery['metrics'], limit: undefined }
      if (kind === 'csv') {
        const limit = await downloadStatsCSV(exportQuery)
        setStatus({ ok: true, text: limit ? shellDashboard.exportMenu.limited(fmt.full(limit)) : t.exported('CSV') })
      } else {
        const { name, limit } = await downloadStatsJSON(exportQuery, dimension, exportColumns)
        setStatus({ ok: true, text: limit ? shellDashboard.exportMenu.limited(fmt.full(limit)) : t.exported(name) })
      }
    } catch {
      setStatus({ ok: false, text: t.exportFailed })
    } finally {
      setBusy(null)
    }
  }

  const columns = [dimension, ...metrics]
  const toggle = (column: string, on: boolean) =>
    setChosen((previous) => (on ? [...previous, column] : previous.filter((candidate) => candidate !== column)))

  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
      <DialogContent
        className="sm:max-w-4xl"
        onCloseAutoFocus={(event) => {
          if (returnFocusRef?.current) {
            event.preventDefault()
            returnFocusRef.current.focus()
          }
        }}
      >
        <DialogHeader>
          <DialogTitle>{t.title(title)}</DialogTitle>
          <DialogDescription>{allowSearch ? t.description : t.descriptionNoSearch}</DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <Input
            aria-label={t.searchLabel(dimension)}
            className="sm:max-w-xs"
            disabled={!allowSearch}
            placeholder={t.searchPlaceholder}
            type="search"
            value={search}
            onChange={(event) => setSearch(event.target.value)}
          />
          <p aria-live="polite" className="text-xs text-muted-foreground" role="status">
            {result.data ? (nextCursor ? t.summaryMore(loaded.length) : t.summary(rows.length, loaded.length)) : ''}
          </p>
        </div>
        <div ref={region} className="max-h-[max(12rem,calc(100dvh-24rem))] overflow-auto rounded-lg" role="region" aria-label={t.tableLabel(title)} tabIndex={0}>
          {result.isError ? (
            <ErrorState detail={result.error?.detail} error={result.error} onRetry={() => void result.refetch()} />
          ) : result.isPending ? (
            <p className="py-12 text-center text-sm text-muted-foreground">{t.loading}</p>
          ) : rows.length === 0 ? (
            loaded.length === 0 ? <EmptyState /> : <p className="py-12 text-center text-sm text-muted-foreground">{t.empty}</p>
          ) : (
            <table aria-label={t.tableLabel(title)} className="w-full text-sm">
              <thead className="sticky top-0 bg-muted text-start">
                <tr>
                  {columns.map((column) => (
                    <th
                      key={column}
                      aria-sort={sort.column === column ? (sort.desc ? 'descending' : 'ascending') : 'none'}
                      className={column === dimension ? 'px-3 py-2 font-medium' : 'px-3 py-2 text-end font-medium'}
                      scope="col"
                    >
                      <button
                        className="inline-flex items-center gap-1 rounded outline-none focus-visible:ring-2 focus-visible:ring-ring"
                        type="button"
                        onClick={() => setSort((current) => ({ column, desc: current.column === column ? !current.desc : column !== dimension }))}
                      >
                        {metricLabel(column)}
                        {sort.column === column ? (sort.desc ? <ArrowDownIcon aria-label={t.sortedDesc} /> : <ArrowUpIcon aria-label={t.sortedAsc} />) : null}
                      </button>
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody ref={body}>
                {rows.map((row, index) => (
                  <tr key={`${String(row[dimension])}:${String(row.country ?? '')}:${index}`} tabIndex={-1} className="scroll-mt-10 outline-none focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid">
                    <td className="max-w-[16rem] px-3 py-2"><span className="block truncate" title={rowLabel(dimension, row, sourcesAreKept, goalName)}>{rowLabel(dimension, row, sourcesAreKept, goalName)}</span></td>
                    {metrics.map((metric) => (
                      <td key={metric} className="px-3 py-2 text-end tabular-nums">{formatBreakdownMetric(metric, row, revenueCurrency)}</td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
        <NamesGrouped report={result.data} />
        {nextCursor ? (
          <div className="flex flex-col items-start gap-2">
            {loadMoreFailed ? <p className="text-xs text-destructive" role="alert">{shell.errorState.fallback}</p> : null}
            <Button aria-disabled={loadingMore} size="sm" type="button" variant="outline" onClick={() => void loadMore()}>
              {loadingMore ? t.loadingMore : t.loadMore}
            </Button>
          </div>
        ) : null}
        <fieldset aria-describedby={noteId} className="flex min-w-0 flex-col gap-2 pt-3" disabled={!canExport}>
          <legend className="sr-only">{t.exportTitle}</legend>
          <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
            <span className="text-xs font-medium">{t.columnsLegend}</span>
            {columns.map((column) => (
              <label key={column} className="flex items-center gap-2 text-sm">
                <Checkbox checked={chosen.includes(column)} onCheckedChange={(on) => toggle(column, on === true)} />
                {metricLabel(column)}
              </label>
            ))}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Button disabled={busy !== null || !canExport} size="sm" type="button" variant="outline" onClick={() => void run('csv')}>
              <DownloadIcon data-icon="inline-start" />
              {busy === 'csv' ? t.exporting : t.csv}
            </Button>
            <Button disabled={busy !== null || !canExport} size="sm" type="button" variant="outline" onClick={() => void run('json')}>
              <DownloadIcon data-icon="inline-start" />
              {busy === 'json' ? t.exporting : t.json}
            </Button>
          </div>
          <p className="text-xs text-muted-foreground" id={noteId}>{canExport ? t.exportScope : t.noPermission}</p>
          {/* Always there: some screen readers announce only a change of the text. */}
          <p className={status?.ok ? 'text-xs text-muted-foreground' : 'sr-only'} role="status">{status?.ok ? status.text : ''}</p>
          {status && !status.ok ? <p className="text-xs text-destructive" role="alert">{status.text}</p> : null}
        </fieldset>
      </DialogContent>
    </Dialog>
  )
}
