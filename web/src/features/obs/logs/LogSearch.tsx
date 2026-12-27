import { useState, type FormEvent } from 'react'

import { ErrorState } from '@/components/ErrorState'
import { InlineCode } from '@/components/InlineCode'
import { OtherZone } from '@/components/TimesIn'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { ApiProblem } from '@/lib/apiProblem'
import { useLoadMore } from '@/lib/useLoadMore'
import { obsLogs as t } from '@/messages/obsLogs'

import { useObsLogSearch } from './api'
import { LogRow } from './LogRow'

export type LogRange = keyof typeof t.ranges
const spans: Record<LogRange, number> = { '1h': 3_600_000, '24h': 86_400_000, '7d': 7 * 86_400_000 }
const floorMinute = (ms: number) => Math.floor(ms / 60_000) * 60_000

type Props = {
  org: string
  site: string
  siteId: number
  timezone: string
  initialQuery?: string
  onQueryChange?: (q: string) => void
  range?: LogRange
  onRangeChange?: (range: LogRange) => void
}

/** Log search: a query box, a range, newest-first rows and a "Load more" button. */
export function LogSearch({ org, site, siteId, timezone, initialQuery = '', onQueryChange, range: selectedRange, onRangeChange }: Props) {
  const [draft, setDraft] = useState(initialQuery)
  const [q, setQ] = useState(initialQuery)
  const [localRange, setLocalRange] = useState<LogRange>('24h')
  const range = selectedRange ?? localRange
  const setRange = onRangeChange ?? setLocalRange
  // The end of the range: now, when the page opens and each time the reader searches or changes the range.
  const [end, setEnd] = useState(() => floorMinute(Date.now()))
  const to = new Date(end + 60_000).toISOString()
  const from = new Date(end + 60_000 - spans[range]).toISOString()
  const logs = useObsLogSearch(siteId, q, from, to)

  function submit(event: FormEvent) {
    event.preventDefault()
    const now = floorMinute(Date.now())
    // The same search within the same minute has the same address, so it is asked again.
    if (draft === q && now === end) void logs.refetch()
    setQ(draft)
    setEnd(now)
    onQueryChange?.(draft.trim())
  }

  const rows = logs.data?.pages.flatMap((page) => page.data) ?? []
  const { list, loadMore, loadMoreError, listError } = useLoadMore<HTMLUListElement>(logs, rows.length, JSON.stringify([siteId, q, range, end]))
  const problem = listError instanceof ApiProblem && listError.status === 400 ? listError : null

  return (
    <div className="flex flex-col gap-4">
      <form className="flex flex-col gap-3 sm:flex-row sm:items-end" onSubmit={submit} role="search">
        <Field className="flex-1">
          <FieldLabel htmlFor="log-query">{t.search}</FieldLabel>
          <Input id="log-query" className="max-sm:min-h-11 font-mono sm:min-h-9" maxLength={300} placeholder={t.searchPlaceholder} value={draft} onChange={(event) => setDraft(event.target.value)} />
          {problem ? (
            <p role="alert" className="text-sm text-destructive">{t.syntaxError(problem.position ?? 0, problem.detail ?? problem.message)}</p>
          ) : <FieldDescription>{t.searchHelp}</FieldDescription>}
        </Field>
        <Field className="sm:w-44">
          <FieldLabel htmlFor="log-range">{t.range}</FieldLabel>
          <Select value={range} onValueChange={(value) => { setRange(value as LogRange); setEnd(floorMinute(Date.now())) }}>
            <SelectTrigger className="max-sm:min-h-11 w-full sm:min-h-9" id="log-range"><SelectValue /></SelectTrigger>
            <SelectContent><SelectGroup>
              {(Object.keys(spans) as LogRange[]).map((key) => <SelectItem key={key} value={key}>{t.ranges[key]}</SelectItem>)}
            </SelectGroup></SelectContent>
          </Select>
        </Field>
        <Button className="max-sm:min-h-11" type="submit">{t.search}</Button>
      </form>
      {logs.isPending ? <Skeleton className="h-40 w-full" aria-label={t.loading} /> : null}
      {listError && !problem ? <ErrorState detail={listError.message} onRetry={() => void logs.refetch()} /> : null}
      {logs.isSuccess && rows.length === 0 ? (
        <p className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">{q.trim() ? t.emptyFiltered : <InlineCode text={t.emptyNone} />}</p>
      ) : null}
      {rows.length > 0 ? <OtherZone timeZone={timezone} /> : null}
      {rows.length > 0 ? (
        <ul ref={list} className="rounded-lg bg-card" aria-label={t.title}>
          {rows.map((log, index) => <LogRow key={`${log.ts}-${index}`} log={log} org={org} site={site} timezone={timezone} />)}
        </ul>
      ) : null}
      {logs.hasNextPage ? (
        <div className="flex flex-col gap-2">
          {loadMoreError ? <p role="alert" className="text-sm text-destructive">{loadMoreError.message}</p> : null}
          <Button type="button" variant="outline" className="self-start" aria-disabled={logs.isFetchingNextPage} onClick={() => void loadMore()}>{logs.isFetchingNextPage ? t.loadingMore : t.loadMore}</Button>
        </div>
      ) : null}
    </div>
  )
}
