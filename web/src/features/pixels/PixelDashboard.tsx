import { useMemo, useState, type FormEvent } from 'react'
import { Area, AreaChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { OtherZone } from '@/components/TimesIn'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog'
import { Field, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import type { Site } from '@/lib/me'
import { resolveRange, type Period } from '@/lib/search'
import { en } from '@/messages/en'
import { pagesSitePixels } from '@/messages/pagesSitePixels'

import { bucketViews, type Granularity } from './buckets'
import { useCreatePixel, usePixels, usePixelStats } from './api'
import { formatViews } from './format'
import { PixelList } from './PixelList'

export { formatViews } from './format'

const PERIODS = ['7d', '30d', '91d', '6mo', '12mo'] as const satisfies readonly Period[]

function CreatePixelDialog({ siteId }: { siteId: number }) {
  const t = pagesSitePixels.dashboard
  const create = useCreatePixel(siteId)
  const [open, setOpen] = useState(false)
  const [name, setName] = useState('')
  const [label, setLabel] = useState('views')
  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    await create.mutateAsync({ name: name.trim(), badge_label: label.trim() })
    setName('')
    setLabel('views')
    setOpen(false)
  }
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild><Button>{t.createPixel}</Button></DialogTrigger>
      <DialogContent>
        <DialogHeader><DialogTitle>{t.createPixel}</DialogTitle><DialogDescription>{t.createDescription}</DialogDescription></DialogHeader>
        <form className="flex flex-col gap-4" onSubmit={(event) => void submit(event)}>
          <FieldGroup>
            <Field><FieldLabel htmlFor="pixel-name">{t.name}</FieldLabel><Input id="pixel-name" maxLength={120} required value={name} onChange={(event) => setName(event.target.value)} /></Field>
            <Field><FieldLabel htmlFor="pixel-label">{t.badgeLabel}</FieldLabel><Input id="pixel-label" maxLength={40} required value={label} onChange={(event) => setLabel(event.target.value)} /></Field>
          </FieldGroup>
          {create.error ? <FieldError>{create.error.message}</FieldError> : null}
          <Button type="submit" disabled={create.isPending || !name.trim() || !label.trim()}>{create.isPending ? t.creating : t.createPixel}</Button>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export function PixelDashboard({ site, homepage }: { site: Site; homepage: string }) {
  const t = pagesSitePixels.dashboard
  const [pixel, setPixel] = useState(0)
  const [period, setPeriod] = useState<Period>('30d')
  const [granularity, setGranularity] = useState<Granularity>('day')
  const range = useMemo(() => resolveRange(period, site.timezone ?? 'UTC', new Date()), [period, site.timezone])
  const pixels = usePixels(site.id)
  const stats = usePixelStats(site.id, { ...range, pixel: pixel || undefined })
  const daily = useMemo(() => bucketViews(stats.data?.daily ?? [], granularity), [stats.data, granularity])
  const summary = stats.data?.summary
  return (
    <PageContainer>
      <PageHeader title={site.name} description={t.description} actions={<CreatePixelDialog siteId={site.id} />} />
      <OtherZone timeZone={site.timezone ?? 'UTC'} />
      <div className="grid grid-cols-2 gap-4 md:grid-cols-4" aria-label={t.summaryLabel}>
        {([[t.summary.today, summary?.today], [t.summary.last7, summary?.last_7], [t.summary.last30, summary?.last_30], [t.summary.total, summary?.total]] as const).map(([label, value]) => (
          <Card key={label}><CardHeader><CardDescription>{label}</CardDescription><CardTitle className="text-2xl tabular-nums">{value === undefined ? '–' : formatViews(value)}</CardTitle></CardHeader></Card>
        ))}
      </div>
      <Card>
        <CardHeader className="flex-row flex-wrap items-start justify-between gap-4">
          <div><CardTitle>{t.views}</CardTitle><CardDescription>{en.pixels.viewsNote}</CardDescription></div>
          <div className="flex flex-wrap gap-2">
          <Select value={period} onValueChange={(value) => setPeriod(value as Period)}>
            <SelectTrigger aria-label={t.periodLabel}><SelectValue /></SelectTrigger>
            <SelectContent>{PERIODS.map((value) => <SelectItem key={value} value={value}>{t.periods[value]}</SelectItem>)}</SelectContent>
          </Select>
          <Select value={granularity} onValueChange={(value) => setGranularity(value as Granularity)}>
            <SelectTrigger aria-label={t.groupByLabel}><SelectValue /></SelectTrigger>
            <SelectContent><SelectItem value="day">{t.byDay}</SelectItem><SelectItem value="week">{t.byWeek}</SelectItem><SelectItem value="month">{t.byMonth}</SelectItem></SelectContent>
          </Select>
          <Select value={String(pixel)} onValueChange={(value) => setPixel(Number(value))}>
            <SelectTrigger aria-label={t.pixelFilterLabel}><SelectValue /></SelectTrigger>
            <SelectContent><SelectItem value="0">{t.allPixels}</SelectItem>{pixels.data?.map((item) => <SelectItem key={item.id} value={String(item.id)}>{item.name}</SelectItem>)}</SelectContent>
          </Select>
          </div>
        </CardHeader>
        <CardContent>
          {stats.isPending ? <p className="text-sm text-muted-foreground" role="status">{t.loadingViews}</p> : null}
          {stats.isError ? <p className="text-sm text-destructive" role="alert">{stats.error.message}</p> : null}
          {stats.data && daily.length === 0 ? <p className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">{t.noViews}</p> : null}
          {daily.length > 0 ? (
            <div className="h-64" role="img" aria-label={t.chartLabel}>
              <ResponsiveContainer width="100%" height="100%">
                <AreaChart accessibilityLayer data={daily} margin={{ left: 0, right: 8 }}>
                  <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 3" />
                  <XAxis dataKey="day" tickLine={false} axisLine={false} minTickGap={24} />
                  <YAxis allowDecimals={false} tickLine={false} axisLine={false} width={36} />
                  <Tooltip />
                  <Area dataKey="direct" name={t.seriesDirect} stackId="views" fill="var(--chart-2)" stroke="var(--chart-2)" />
                  <Area dataKey="proxy" name={t.seriesProxy} stackId="views" fill="var(--chart-1)" stroke="var(--chart-1)" />
                </AreaChart>
              </ResponsiveContainer>
            </div>
          ) : null}
        </CardContent>
      </Card>
      {pixels.isError ? <p className="text-sm text-destructive" role="alert">{pixels.error.message}</p> : null}
      {pixels.data ? <PixelList siteId={site.id} pixels={pixels.data} homepage={homepage} /> : null}
      <Card>
        <CardHeader><CardTitle>{t.countries}</CardTitle><CardDescription>{en.pixels.noCountryNote}</CardDescription></CardHeader>
        <CardContent>
          {stats.data?.countries.length ? <ol className="flex flex-col gap-2">{stats.data.countries.slice(0, 10).map((country) => <li className="flex justify-between" key={country.country}><span>{country.country}</span><span className="tabular-nums">{formatViews(country.views)}</span></li>)}</ol> : <p className="text-sm text-muted-foreground">{t.noCountries}</p>}
        </CardContent>
      </Card>
    </PageContainer>
  )
}
