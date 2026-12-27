import { DetailsGone, detailsGone } from '@/components/ErrorState'
import { useState } from 'react'

import { InfoTip } from '@/components/InfoTip'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { fmt } from '@/lib/format'
import { appsMoreProduct as t } from '@/messages/appsMoreProduct'

import type { AppSearch } from '../search'
import { formatShare, useAdoption, type AdoptionDimension } from './api'

// Tabs in display order; their labels are in the catalogue under the same keys.
const DIMENSIONS: readonly AdoptionDimension[] = ['release', 'platform', 'country', 'os', 'device']

export function AdoptionCard({ siteId, search, timezone }: { siteId: number; search: AppSearch; timezone: string }) {
  const [by, setBy] = useState<AdoptionDimension>('release')
  const adoption = useAdoption(siteId, search, timezone, by)
  const rows = [...(adoption.data?.totals ?? [])].sort((a, b) => b.installs - a.installs)
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t.adoption.title} <InfoTip label={t.adoption.about}>{t.adoption.tip}</InfoTip></CardTitle>
        <Tabs className="min-w-0" value={by} onValueChange={(value) => setBy(value as AdoptionDimension)}>
          <TabsList aria-label={t.adoption.by} className="max-w-full max-sm:h-auto! max-sm:flex-wrap max-sm:justify-start">
            {DIMENSIONS.map((value) => <TabsTrigger key={value} value={value} className="max-sm:max-w-full max-sm:flex-none max-sm:hyphens-auto max-sm:whitespace-normal max-sm:wrap-anywhere">{t.adoption.dimensions[value]}</TabsTrigger>)}
          </TabsList>
        </Tabs>
      </CardHeader>
      <CardContent>
        {adoption.isPending ? <p role="status" className="text-sm text-muted-foreground">{t.adoption.loading}</p> : null}
        {detailsGone(adoption.error) ? <DetailsGone detail={adoption.error?.message} /> : adoption.isError ? <p role="alert" className="text-sm text-destructive">{adoption.error.message}</p> : null}
        {adoption.data && rows.length === 0 ? <p className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">{t.adoption.empty}</p> : null}
        {rows.length > 0 ? (
          <Table aria-label={t.adoption.byDimension[by]}>
            <TableHeader><TableRow><TableHead>{t.adoption.dimensions[by]}</TableHead><TableHead className="text-end">{t.adoption.installs}</TableHead><TableHead className="text-end">{t.adoption.share}</TableHead></TableRow></TableHeader>
            <TableBody>
              {rows.map((row) => (
                <TableRow key={row.value}>
                  <TableCell>{row.value || t.adoption.unknown}</TableCell>
                  <TableCell className="text-end tabular-nums">{fmt.number(row.installs)}</TableCell>
                  <TableCell className="text-end tabular-nums">{formatShare(row.share)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        ) : null}
      </CardContent>
    </Card>
  )
}
