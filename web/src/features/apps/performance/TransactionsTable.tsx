import { Link } from '@tanstack/react-router'
import { useMemo, useState } from 'react'

import { fmt } from '@/lib/format'
import { appsMorePerformance as t } from '@/messages/appsMorePerformance'

import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '../CardTable'
import { formatMs, formatRate } from '../format'
import type { AppSearch } from '../search'
import type { TransactionRowData, TransactionSort } from './api'

/** Header of a sortable column; percentile names are not translated. */
const columnLabel = (key: TransactionSort): string => (key === 'count' ? t.common.count : key === 'errors' ? t.table.errors : key)

const value = (row: TransactionRowData, key: TransactionSort): number => (key === 'p50' ? row.p50_ms : key === 'p95' ? row.p95_ms : key === 'count' ? row.count : row.errors)

/** Transactions with percentiles, throughput and error rate; sortable by p50, p95, count and errors (slowest p95 first by default). */
export function TransactionsTable({ org, site, rows, search, label = t.common.transactions }: { org: string; site: string; rows: TransactionRowData[]; search: AppSearch; label?: string }) {
  const [sort, setSort] = useState<TransactionSort>('p95')
  const sorted = useMemo(() => [...rows].sort((a, b) => value(b, sort) - value(a, sort) || a.name.localeCompare(b.name)), [rows, sort])
  return (
    <Table aria-label={label}>
      <TableHeader>
        <TableRow>
          <TableHead>{t.common.transaction}</TableHead>
          <TableHead>{t.common.op}</TableHead>
          {(['p50', 'p95'] as const).map((key) => <SortHead key={key} column={key} sort={sort} onSort={setSort} />)}
          <TableHead className="text-end">p99</TableHead>
          <SortHead column="count" sort={sort} onSort={setSort} />
          <TableHead className="text-end">{t.table.perMinute}</TableHead>
          <SortHead column="errors" sort={sort} onSort={setSort} />
          <TableHead className="text-end">{t.common.errorRate}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {sorted.map((row) => (
          <TableRow key={`${row.name}|${row.op}`}>
            <TableCell className="max-w-80 min-w-40 font-medium whitespace-normal wrap-anywhere">
              <Link className="underline" to="/app/$org/$site/performance/$transaction" params={{ org, site, transaction: row.name }} search={{ period: search.period, release: search.release, environment: search.environment, platform: search.platform }}>{row.name}</Link>
            </TableCell>
            <TableCell label={t.common.op} className="text-muted-foreground">{row.op || t.common.notAvailable}</TableCell>
            <TableCell label="p50" className="text-end tabular-nums">{formatMs(row.p50_ms)}</TableCell>
            <TableCell label="p95" className="text-end tabular-nums">{formatMs(row.p95_ms)}</TableCell>
            <TableCell label="p99" className="text-end tabular-nums">{formatMs(row.p99_ms)}</TableCell>
            <TableCell label={t.common.count} className="text-end tabular-nums">{fmt.number(row.count)}</TableCell>
            <TableCell label={t.table.perMinute} className="text-end tabular-nums">{row.throughput_per_min.toFixed(2)}</TableCell>
            <TableCell label={t.table.errors} className="text-end tabular-nums">{fmt.number(row.errors)}</TableCell>
            <TableCell label={t.common.errorRate} className="text-end tabular-nums">{formatRate(row.error_rate)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

function SortHead({ column, sort, onSort }: { column: TransactionSort; sort: TransactionSort; onSort: (key: TransactionSort) => void }) {
  return (
    <TableHead className="text-end" aria-sort={sort === column ? 'descending' : 'none'}>
      <button type="button" className={sort === column ? 'font-semibold underline' : ''} onClick={() => onSort(column)}>{columnLabel(column)}</button>
    </TableHead>
  )
}
