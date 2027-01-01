import { Link } from '@tanstack/react-router'
import { useState } from 'react'

import { ErrorState } from '@/components/ErrorState'
import { InfoTip } from '@/components/InfoTip'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { appsMorePerformance as t } from '@/messages/appsMorePerformance'

import { useAppReleases } from '../api'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '../CardTable'
import { formatMs } from '../format'
import type { AppSearch } from '../search'
import { useRegressions } from './api'

/** Release-over-release p95 regressions: pick a base and a target release; the newest two are the default. */
export function RegressionsCard({ org, site, siteId, timezone, search }: { org: string; site: string; siteId: number; timezone: string; search: AppSearch }) {
  const releases = useAppReleases(siteId, { period: search.period }, timezone)
  const names = releases.data?.releases.map((item) => item.release) ?? []
  const [picked, setPicked] = useState<{ base?: string; target?: string }>({})
  const target = picked.target ?? names[0] ?? ''
  const base = picked.base ?? names[1] ?? ''
  const regressions = useRegressions(siteId, search, timezone, base, target)
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t.regressions.title} <InfoTip label={t.regressions.about}>{t.regressions.tip}</InfoTip></CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {releases.isError ? <ErrorState level="page" detail={releases.error.message} error={releases.error} onRetry={() => void releases.refetch()} /> : names.length < 2 ? <p className="text-sm text-muted-foreground">{t.regressions.needTwo}</p> : (
          <>
            <div className="flex flex-wrap items-center gap-2 text-sm">
              <Select value={base} onValueChange={(value) => setPicked({ ...picked, base: value })}>
                <SelectTrigger className="max-w-full sm:max-w-[min(20rem,100%)]" aria-label={t.regressions.baseRelease}><SelectValue /></SelectTrigger>
                <SelectContent position="popper" collisionPadding={8} className="max-w-[min(32rem,calc(100vw-1rem))]">{names.map((name) => <SelectItem key={name} value={name} className="wrap-anywhere">{name}</SelectItem>)}</SelectContent>
              </Select>
              <span aria-hidden>{t.regressions.to}</span>
              <Select value={target} onValueChange={(value) => setPicked({ ...picked, target: value })}>
                <SelectTrigger className="max-w-full sm:max-w-[min(20rem,100%)]" aria-label={t.regressions.targetRelease}><SelectValue /></SelectTrigger>
                <SelectContent position="popper" collisionPadding={8} className="max-w-[min(32rem,calc(100vw-1rem))]">{names.map((name) => <SelectItem key={name} value={name} className="wrap-anywhere">{name}</SelectItem>)}</SelectContent>
              </Select>
            </div>
            {regressions.isError ? <ErrorState level="page" detail={regressions.error.message} error={regressions.error} onRetry={() => void regressions.refetch()} /> : null}
            {regressions.data && regressions.data.regressions.length === 0 ? <p className="text-sm text-muted-foreground">{t.regressions.empty}</p> : null}
            {regressions.data && regressions.data.regressions.length > 0 ? (
              <Table aria-label={t.regressions.title}>
                <TableHeader><TableRow><TableHead>{t.common.transaction}</TableHead><TableHead className="text-end">{t.regressions.baseP95}</TableHead><TableHead className="text-end">{t.regressions.targetP95}</TableHead><TableHead className="text-end">{t.regressions.change}</TableHead></TableRow></TableHeader>
                <TableBody>
                  {regressions.data.regressions.map((row) => (
                    <TableRow key={`${row.name}|${row.op}`}>
                      <TableCell className="max-w-80 min-w-40 font-medium whitespace-normal wrap-anywhere"><Link className="underline" to="/app/$org/$site/performance/$transaction" params={{ org, site, transaction: row.name }} search={{ period: search.period }}>{row.name}</Link></TableCell>
                      <TableCell label={t.regressions.baseP95} className="text-end tabular-nums">{formatMs(row.base_p95_ms)}</TableCell>
                      <TableCell label={t.regressions.targetP95} className="text-end tabular-nums">{formatMs(row.target_p95_ms)}</TableCell>
                      <TableCell label={t.regressions.change} className="text-end tabular-nums text-destructive">+{(row.delta * 100).toFixed(0)}%</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            ) : null}
          </>
        )}
      </CardContent>
    </Card>
  )
}
