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
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { AppListEmpty } from './AppEmptyState'
import { AppFilters } from './AppFilters'
import { AvailableFrom } from './AvailableFrom'
import { IssueBulkBar } from './IssueBulkBar'
import { IssueSearchBar } from './IssueSearchBar'
import { useAppIssues, type AppIssueRow } from './api'
import { dayInZone } from './format'
import { issueKindLabel, issueStatusLabel } from './labels'
import { hasAppFilters, appQuery, issueSearchQuery, ISSUE_KINDS, ISSUE_SORTS, ISSUE_STATUSES, type AppIssuesSearch, type AppSearch, type IssueSort, type IssueStatusTab } from './search'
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

/** Issue rows shared by the overview's top issues and the issues page. */
export function IssueRowsTable({ org, site, timezone, issues, search, selection, setupHint = false }: { org: string; site: string; timezone: string; issues: AppIssueRow[]; search: AppSearch; selection?: IssueSelection; setupHint?: boolean }) {
  if (issues.length === 0) return <AppListEmpty text={t.table.empty} org={org} site={site} filtered={!setupHint} />
  return (
    <Table>
      <TableHeader>
        <TableRow>
          {selection ? (
            <TableHead className="w-8">
              <Checkbox aria-label={t.table.selectAllOnPage} checked={issues.every((issue) => selection.selected.has(issue.id))} onCheckedChange={(checked) => selection.onToggleAll(checked === true)} />
            </TableHead>
          ) : null}
          <TableHead>{t.table.trend}</TableHead><TableHead>{t.table.issue}</TableHead><TableHead>{t.table.firstLastSeen}</TableHead>
          <TableHead>{t.table.releases}</TableHead><TableHead className="text-end">{t.table.events}</TableHead><TableHead className="text-end">{t.table.users}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {issues.map((issue) => (
          <TableRow key={issue.id} data-state={selection?.selected.has(issue.id) ? 'selected' : undefined}>
            {selection ? <TableCell><Checkbox aria-label={t.table.select(issue.title)} checked={selection.selected.has(issue.id)} onCheckedChange={() => selection.onToggle(issue.id)} /></TableCell> : null}
            <TableCell><Sparkline values={issue.sparkline} /></TableCell>
            <TableCell className="max-w-md whitespace-normal">
              <div className="flex flex-wrap items-center gap-2">
                <Link className="font-medium underline-offset-2 hover:underline" to="/app/$org/$site/issues/$issue" params={{ org, site, issue: String(issue.id) }} search={{ period: search.period, release: search.release, environment: search.environment, platform: search.platform }}>{issue.title}</Link>
                <StatusBadge status={issue.status} />
              </div>
              <div className="text-xs text-muted-foreground"><span>{issue.error_type}</span> · {issueKindLabel(issue.kind)}</div>
            </TableCell>
            <TableCell className="text-xs text-muted-foreground">{dayInZone(issue.first_seen, timezone)} / {dayInZone(issue.last_seen, timezone)}</TableCell>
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
  const listKey = appQuery(search, timezone, { ...filters, offset: offset || undefined }).toString()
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
            <SelectContent>{ISSUE_SORTS.map((sort) => <SelectItem key={sort} value={sort}>{t.table.sort[sort]}</SelectItem>)}</SelectContent>
          </Select>
          <form role="search" className="max-w-full" onSubmit={(event) => { event.preventDefault(); change({ q: query.trim() || undefined }) }}>
            <Input aria-label={t.table.searchLabel} className="w-48 max-w-full" placeholder={t.table.searchPlaceholder} value={query} onChange={(event) => setQuery(event.target.value)} />
          </form>
        </div>
      </div>
      <IssueSearchBar siteId={siteId} value={search.query ?? ''} error={issues.error} onRetry={() => void issues.refetch()} canEdit={canEdit} canSearchUsers={canSearchUsers} onSubmit={(next) => change({ query: next || undefined })} />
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
      {issues.data ? <IssueRowsTable timezone={timezone} org={org} site={site} issues={issues.data.issues} search={search} selection={selection} setupHint={!filtered} /> : null}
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
