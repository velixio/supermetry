import { Link } from '@tanstack/react-router'
import { useEffect, useRef, useState } from 'react'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { OtherZone } from '@/components/TimesIn'
import { Badge } from '@/components/ui/badge'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { fmt } from '@/lib/format'
import { formatRelativeTime } from '@/lib/i18n/intl'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'
import { appsMoreReleases } from '@/messages/appsMoreReleases'
import { mainIntegrations } from '@/messages/mainIntegrations'

import { AppListEmpty } from './AppEmptyState'
import { AppFilters } from './AppFilters'
import { AvailableFrom } from './AvailableFrom'
import { IssueBulkBar } from './IssueBulkBar'
import { IssueSearchBar } from './IssueSearchBar'
import { useAppIssues, type AppIssueRow } from './api'
import { issueKindLabel, issueStatusLabel } from './labels'
import { appPeriods, hasAppFilters, appQuery, issueSearchQuery, ISSUE_KINDS, ISSUE_SORTS, ISSUE_STATUSES, type AppIssuesSearch, type AppSearch, type IssueSort, type IssueStatusTab } from './search'
import { PageButton } from './PageButton'
import { ReleaseName } from './ReleaseName'
import { Sparkline } from './Sparkline'

const PAGE_SIZE = 50
const ALL = '__all__'

export function StatusBadge({ status }: { status: string }) {
  const variant = status === 'regressed' ? 'destructive' : status === 'open' ? 'default' : 'secondary'
  return <Badge variant={variant}>{issueStatusLabel(status)}</Badge>
}

/** Row checkboxes of the issues page: which ids are checked and how to change that. */
export type IssueSelection = { selected: ReadonlySet<number>; onToggle: (id: number) => void; onToggleAll: (all: boolean) => void }

function IssueSeen({ value, timezone, now }: { value: string; timezone: string; now: number }) {
  const age = (now - Date.parse(value)) / 1000
  const exact = `${fmt.dateTime(value, timezone, 'medium')} · ${timezone}`
  const recent = age >= 0 && age < 86400
  const text = !recent ? fmt.dateTime(value, timezone)
    : age < 60 ? formatRelativeTime(-Math.floor(age), 'second')
    : age < 3600 ? formatRelativeTime(-Math.floor(age / 60), 'minute')
    : formatRelativeTime(-Math.floor(age / 3600), 'hour')
  return (
    <time dateTime={value} title={exact} aria-label={exact} className="block text-xs tabular-nums">
      {text}
      {recent && <span className="block text-muted-foreground">{fmt.time(value, timezone)}</span>}
    </time>
  )
}

type SortColumn = Exclude<IssueSort, `${string}_asc`>
type Sorting = { sort: IssueSort; onSort: (sort: IssueSort) => void }

function columnName(column: SortColumn) {
  return column === 'first_seen' ? appsMoreReleases.table.firstSeen : t.table.sort[column]
}

function OrderHeading({ column, sorting }: { column: SortColumn; sorting?: Sorting }) {
  const active = sorting?.sort === column || sorting?.sort === `${column}_asc`
  const ascending = sorting?.sort === `${column}_asc`
  return (
    <TableHead scope="col" className={column === 'events' || column === 'users' ? 'text-end' : undefined}
      aria-sort={active ? ascending ? 'ascending' : 'descending' : undefined}>
      {sorting ? (
        <button type="button" className="inline-flex min-h-9 items-center gap-1 hover:underline max-sm:min-h-11"
          onClick={() => sorting.onSort(active && !ascending ? `${column}_asc` : column)}>
          {columnName(column)}<span aria-hidden="true">{active ? ascending ? '↑' : '↓' : '↕'}</span>
        </button>
      ) : columnName(column)}
    </TableHead>
  )
}

/** Issue rows shared by the overview's top issues and the issues page. */
export function IssueRowsTable({ org, site, timezone, issues, search, selection, sorting, pending = false, setupHint = false }: { org: string; site: string; timezone: string; issues: AppIssueRow[]; search: AppSearch & { status?: IssueStatusTab }; selection?: IssueSelection; sorting?: Sorting; pending?: boolean; setupHint?: boolean }) {
  const period = appPeriods().find(([value]) => value === search.period)?.[1]
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 30_000)
    return () => window.clearInterval(timer)
  }, [])
  if (!pending && issues.length === 0) return <AppListEmpty text={t.table.empty} org={org} site={site} filtered={!setupHint} />
  return (
    <Table>
      <TableHeader>
        <TableRow>
          {selection ? (
            <TableHead className="w-8">
              <Checkbox aria-label={t.table.selectAllOnPage} disabled={pending} checked={!pending && issues.every((issue) => selection.selected.has(issue.id))} onCheckedChange={(checked) => selection.onToggleAll(checked === true)} />
            </TableHead>
          ) : null}
          <TableHead className="max-sm:hidden">{t.table.trend}</TableHead><TableHead>{t.table.issue}</TableHead><OrderHeading column="last_seen" sorting={sorting} /><OrderHeading column="first_seen" sorting={sorting} />
          <TableHead>{t.table.releases}</TableHead><OrderHeading column="events" sorting={sorting} /><OrderHeading column="users" sorting={sorting} />
        </TableRow>
      </TableHeader>
      <TableBody>
        {issues.map((issue) => (
          <TableRow key={issue.id} data-state={selection?.selected.has(issue.id) ? 'selected' : undefined}>
            {selection ? <TableCell><Checkbox aria-label={t.table.select(issue.title)} checked={selection.selected.has(issue.id)} onCheckedChange={() => selection.onToggle(issue.id)} /></TableCell> : null}
            <TableCell className="max-sm:hidden"><Sparkline values={issue.sparkline} period={period} /></TableCell>
            <TableCell className="max-w-md whitespace-normal max-sm:min-w-36">
              <div className="flex flex-wrap items-center gap-2">
                <Link className="min-w-0 font-medium wrap-anywhere underline-offset-2 hover:underline" to="/app/$org/$site/issues/$issue" params={{ org, site, issue: String(issue.id) }} search={{ period: search.period, release: search.release, environment: search.environment, platform: search.platform }}>{issue.title}</Link>
                {issue.status !== search.status && <StatusBadge status={issue.status} />}
              </div>
              <div className="text-xs text-muted-foreground wrap-anywhere">
                {issue.error_type && !issue.title.includes(issue.error_type) && <><span>{issue.error_type}</span> · </>}
                {issueKindLabel(issue.kind)}
              </div>
              <div className="mt-1 sm:hidden"><Sparkline values={issue.sparkline} period={period} /></div>
            </TableCell>
            <TableCell><IssueSeen value={issue.last_seen} timezone={timezone} now={now} /></TableCell>
            <TableCell className="text-muted-foreground"><IssueSeen value={issue.first_seen} timezone={timezone} now={now} /></TableCell>
            <TableCell className="text-xs">{issue.first_release === issue.last_release ? null : <><ReleaseName name={issue.first_release} /> → </>}<ReleaseName name={issue.last_release} /></TableCell>
            <TableCell className="text-end tabular-nums">{fmt.number(issue.events)}</TableCell>
            <TableCell className="text-end tabular-nums">{fmt.number(issue.users)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

export function IssuesTable({ org, site, siteId, timezone, search, onSearch, canEdit = false, canSearchUsers = false }: {
  org: string; site: string; siteId: number; timezone: string; search: AppIssuesSearch; onSearch: (next: AppIssuesSearch) => void; canEdit?: boolean; canSearchUsers?: boolean
}) {
  const offset = search.offset ?? 0
  const filters = { status: search.status === 'all' ? undefined : search.status, kind: search.kind, q: search.q, query: issueSearchQuery(search) }
  const issues = useAppIssues(siteId, search, timezone, { ...filters, sort: search.sort, limit: PAGE_SIZE, offset: offset || undefined })
  const [query, setQuery] = useState(search.q ?? '')
  const [selected, setSelected] = useState<ReadonlySet<number>>(new Set())
  const [allMatching, setAllMatching] = useState(false)
  const [bulkNote, setBulkNote] = useState('')
  // A different list (filters, search or page) starts with nothing checked.
  const listKey = appQuery(search, timezone, { ...filters, sort: search.sort, offset: offset || undefined }).toString()
  useEffect(() => { setSelected(new Set()); setAllMatching(false) }, [listKey])
  // A bulk action takes its bar away, so the focus goes to the line that says what happened.
  const note = useRef<HTMLParagraphElement>(null)
  const bulkBar = useRef<HTMLDivElement>(null)
  useEffect(() => { if (bulkNote) note.current?.focus() }, [bulkNote])
  const rows = issues.data?.issues ?? []
  const total = issues.data?.total ?? 0
  const selection: IssueSelection | undefined = canEdit ? {
    selected,
    onToggle: (id) => { setBulkNote(''); setAllMatching(false); setSelected((current) => { const next = new Set(current); if (!next.delete(id)) next.add(id); return next }) },
    onToggleAll: (all) => { setBulkNote(''); setAllMatching(false); setSelected(all ? new Set(rows.map((row) => row.id)) : new Set()) },
  } : undefined
  const matchTarget = { query: issueSearchQuery(search) ?? '', params: appQuery(search, timezone, filters).toString() }
  // Any filter change returns to the first page.
  const change = (patch: Partial<AppIssuesSearch>) => onSearch({ ...search, offset: undefined, ...patch })
  const nextOffset = issues.data?.next_offset ?? null
  const filtered = hasAppFilters(search) || Boolean(search.q || search.query || search.kind) || (search.status !== 'open' && search.status !== 'all')
  return (
    <PageContainer>
      <PageHeader title={t.table.title} description={t.table.description} actions={<AppFilters siteId={siteId} timezone={timezone} search={search} showProcess onSearch={(next) => change(next)} />} />
      <div className="flex flex-wrap items-center justify-between gap-3">
        <Tabs value={search.status} onValueChange={(value) => change({ status: value as IssueStatusTab })}>
          <TabsList className="max-sm:h-auto! max-sm:flex-wrap max-sm:justify-start">{ISSUE_STATUSES.map((status) => <TabsTrigger key={status} value={status}>{t.table.status[status]}</TabsTrigger>)}</TabsList>
        </Tabs>
        <div className="flex max-w-full min-w-0 flex-wrap gap-2">
          <Select value={search.kind ?? ALL} onValueChange={(value) => change({ kind: value === ALL ? undefined : value })}>
            <SelectTrigger aria-label={t.table.kind} className="max-w-full"><SelectValue /></SelectTrigger>
            <SelectContent><SelectItem value={ALL}>{t.table.allKinds}</SelectItem>{ISSUE_KINDS.map((kind) => <SelectItem key={kind} value={kind}>{issueKindLabel(kind)}</SelectItem>)}</SelectContent>
          </Select>
          <Select value={search.sort} onValueChange={(value) => change({ sort: value as IssueSort })}>
            <SelectTrigger aria-label={t.table.sortBy} className="max-w-full"><SelectValue /></SelectTrigger>
            <SelectContent>
              {ISSUE_SORTS.map((sort) => {
                const ascending = sort.endsWith('_asc')
                return (
                  <SelectItem key={sort} value={sort}>
                    {columnName(sort.replace(/_asc$/, '') as SortColumn)} <span aria-hidden="true">{ascending ? '↑' : '↓'}</span>
                    <span className="sr-only">{ascending ? mainIntegrations.ascending : mainIntegrations.descending}</span>
                  </SelectItem>
                )
              })}
            </SelectContent>
          </Select>
          <form className="max-w-full" onSubmit={(event) => { event.preventDefault(); change({ q: query.trim() || undefined }) }}>
            <Input type="search" aria-label={t.table.searchPlaceholder} className="w-48 max-w-full" placeholder={t.table.searchPlaceholder} value={query} onChange={(event) => setQuery(event.target.value)} />
          </form>
        </div>
      </div>
      <IssueSearchBar siteId={siteId} sort={search.sort} value={search.query ?? ''} error={issues.error} onRetry={() => void issues.refetch()} canEdit={canEdit} canSearchUsers={canSearchUsers} onSubmit={(next, sort = search.sort) => change({ query: next || undefined, sort })} />
      {selection && selected.size > 0 ? (
        <div ref={bulkBar} className="flex flex-col gap-2">
          <IssueBulkBar siteId={siteId} count={allMatching ? total : selected.size} matching={allMatching} target={allMatching ? matchTarget : { ids: [...selected] }} onDone={(summary) => { setBulkNote(summary); setSelected(new Set()); setAllMatching(false) }} />
          {!allMatching && selected.size === rows.length && total > rows.length ? (
            <p className="text-sm text-muted-foreground">
              {t.table.selectedOnPage(rows.length)} <button type="button" className="underline" onClick={() => { setAllMatching(true); bulkBar.current?.querySelector('button')?.focus() }}>{t.table.selectAllMatching(fmt.number(total))}</button>
            </p>
          ) : null}
        </div>
      ) : null}
      <p ref={note} role="status" tabIndex={-1} className="rounded-sm text-sm text-muted-foreground empty:sr-only">{bulkNote}</p>
      <AvailableFrom day={issues.data?.data_available_from} />
      {issues.isPending ? <p role="status" className="text-sm text-muted-foreground">{t.table.loading}</p> : null}
      {issues.data?.issues.length ? <OtherZone timeZone={timezone} /> : null}
      {issues.data || issues.isPending ? <IssueRowsTable pending={issues.isPending} timezone={timezone} org={org} site={site} issues={rows} search={search} selection={selection} sorting={{ sort: search.sort, onSort: (sort) => change({ sort }) }} setupHint={!filtered} /> : null}
      {/* Also while a page loads, so that its button keeps the focus. */}
      <div className="flex flex-wrap items-center justify-between gap-2 text-sm text-muted-foreground">
        <span>{!issues.data ? null : issues.data.total === 0 ? t.table.none : t.table.range(offset + 1, offset + issues.data.issues.length, fmt.number(issues.data.total))}</span>
        <div className="flex flex-wrap gap-2">
          <PageButton off={offset === 0} onClick={() => onSearch({ ...search, offset: Math.max(0, offset - PAGE_SIZE) || undefined })}>{t.table.previous}</PageButton>
          <PageButton off={nextOffset === null} onClick={() => onSearch({ ...search, offset: nextOffset ?? undefined })}>{t.table.next}</PageButton>
        </div>
      </div>
    </PageContainer>
  )
}
