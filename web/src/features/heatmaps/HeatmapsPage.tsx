import { useEffect, useRef, useState, type ReactNode } from 'react'
import { InfoTip } from '@/components/InfoTip'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { ErrorState } from '@/components/ErrorState'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Field, FieldLabel } from '@/components/ui/field'
import { Skeleton } from '@/components/ui/skeleton'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { fmt } from '@/lib/format'
import { useStats } from '@/lib/stats'

import { useHeatmapReport, useHeatmapSite } from './api'
import type { HeatmapCell, HeatmapDevice, ScrollBand } from './types'
import { previewURL } from './previewURL'
import { en } from '@/messages/en'
import { mainLinks } from '@/messages/mainLinks'
import { ui } from '@/messages/ui'
import { uiOnboarding } from '@/messages/uiOnboarding'
import { dataErrors } from '@/messages/dataErrors'
import { pagesReportHeatmaps } from '@/messages/pagesReportHeatmaps'

const frameWidths: Record<HeatmapDevice, number> = {
  mobile: 390,
  tablet: 820,
  desktop: 1280,
}

type HeatmapsPageProps = {
  siteId: number
  orgId: number
  dateRange: { from: string; to: string }
  device: HeatmapDevice
  path: string
  onChange: (value: { device: HeatmapDevice; path: string }) => void
  /** Filter and date controls, placed in the page header row. */
  toolbar?: ReactNode
}

function pageHeight(cells: HeatmapCell[]): number {
  let highestCell = 0
  for (const cell of cells) highestCell = Math.max(highestCell, cell.gy)
  return Math.max(640, (highestCell + 1) * 20)
}

function ClickCanvas({ cells, height, width }: { cells: HeatmapCell[]; height: number; width: number }) {
  const canvasRef = useRef<HTMLCanvasElement>(null)

  useEffect(() => {
    const canvas = canvasRef.current
    const context = canvas?.getContext('2d')
    if (!canvas || !context) return
    const renderWidth = Math.min(width, 640)
    const renderHeight = Math.min(height, 8_192)
    canvas.width = renderWidth
    canvas.height = renderHeight
    context.clearRect(0, 0, renderWidth, renderHeight)
    context.setTransform(renderWidth / width, 0, 0, renderHeight / height, 0, 0)
    let maximum = 0
    for (const cell of cells) maximum = Math.max(maximum, cell.clicks)
    if (maximum === 0) return

    for (const cell of cells) {
      const strength = cell.clicks / maximum
      const x = ((cell.gx + 0.5) / 100) * width
      const y = cell.gy * 20 + 10
      const radius = 22 + strength * 26
      const gradient = context.createRadialGradient(x, y, 0, x, y, radius)
      gradient.addColorStop(0, `rgba(244, 63, 94, ${0.55 + strength * 0.35})`)
      gradient.addColorStop(0.45, `rgba(249, 115, 22, ${0.3 + strength * 0.3})`)
      gradient.addColorStop(1, 'rgba(250, 204, 21, 0)')
      context.fillStyle = gradient
      context.beginPath()
      context.arc(x, y, radius, 0, Math.PI * 2)
      context.fill()
    }
  }, [cells, height, width])

  return (
    <canvas
      ref={canvasRef}
      aria-label={pagesReportHeatmaps.clickOverlay}
      className="pointer-events-none absolute inset-0 h-full w-full blur-[1px]"
    />
  )
}

function ScrollOverlay({ bands, showBars = false }: { bands: ScrollBand[]; showBars?: boolean }) {
  return (
    <div aria-label={pagesReportHeatmaps.scrollOverlay} className="pointer-events-none absolute inset-0 isolate">
      {bands.map((item) => {
        const percentage = Math.round(item.share * 100)
        return (
          <div
            key={item.band}
            className="absolute inset-x-0 bg-chart-1/10"
            style={{ top: `${Math.max(0, item.band - 10)}%`, height: '10%' }}
          >
            {showBars ? <div className="h-full border-b border-background bg-chart-1/40" style={{ width: `${percentage}%` }} /> : null}
            <span className="absolute inset-e-2 top-1 z-10 rounded-md bg-background px-2 py-1 text-xs font-medium">
              {pagesReportHeatmaps.scrollBand(item.band, percentage)}
            </span>
          </div>
        )
      })}
      <div className="absolute inset-0 bg-gradient-to-b from-transparent via-accent/10 to-accent/40" />
    </div>
  )
}

function DemoPreview({ cells, device, path, bands }: {
  cells: HeatmapCell[]
  device: HeatmapDevice
  path: string
  bands: ScrollBand[]
}) {
  const width = frameWidths[device]
  return (
    <div role="region" aria-label={pagesReportHeatmaps.preview} className="flex flex-wrap justify-center gap-3">
      <div className="relative min-w-0 flex-1 basis-60 overflow-hidden rounded-lg border bg-background" style={{ maxWidth: width, height: 640 }}>
        <div className="flex items-center justify-between gap-3 border-b p-4 text-sm">
          <span className="font-semibold">{ui.sidebar.demo}</span>
          <bdi className="truncate" dir="ltr">{path}</bdi>
        </div>
        <div className="mx-auto grid h-28 max-w-md place-items-center px-4 text-center text-xl font-semibold text-balance">
          {en.auth.signInDescription}
        </div>
        <div aria-hidden="true" className="absolute inset-x-[10%] top-[290px] flex h-28 items-end gap-2 rounded-lg bg-muted p-4">
          {[25, 42, 35, 52, 64, 50, 76, 93].map((value) => (
            <div key={value} className="flex-1 rounded-t bg-chart-1/60" style={{ height: `${value}%` }} />
          ))}
        </div>
        <ClickCanvas cells={cells} height={640} width={width} />
        {[
          { y: 210, label: en.auth.createAccount },
          { y: 470, label: uiOnboarding.checklist.sampleData },
        ].map(({ y, label }) => {
          const clicks = cells.reduce((sum, cell) => Math.abs(cell.gy * 20 + 10 - y) <= 20 ? sum + cell.clicks : sum, 0)
          return (
            <div key={y} className="absolute inset-x-2 text-center text-sm" style={{ top: y - 24 }}>
              <div className="mx-auto grid h-12 max-w-60 place-items-center rounded-lg border border-foreground/30 px-2 font-semibold">
                <span className="rounded bg-background/65 px-1">{label}</span>
              </div>
              <p className="mt-2 text-xs tabular-nums">{mainLinks.columns.clicks} {fmt.number(clicks)}</p>
            </div>
          )
        })}
      </div>
      {bands.length > 0 ? (
        <div className="relative h-[640px] w-60 max-w-full overflow-hidden rounded-lg bg-background">
          <ScrollOverlay bands={bands} showBars />
        </div>
      ) : null}
    </div>
  )
}

function Preview({
  cells,
  device,
  host,
  path,
  scrollBands,
  showScroll,
}: {
  cells: HeatmapCell[]
  device: HeatmapDevice
  host: string
  path: string
  scrollBands: ScrollBand[]
  showScroll: boolean
}) {
  const source = previewURL(host, path)
  const [frameState, setFrameState] = useState<'loading' | 'loaded' | 'blocked'>('loading')
  const fallbackTimer = useRef<number | undefined>(undefined)
  const height = pageHeight(cells)
  const width = frameWidths[device]

  useEffect(() => {
    setFrameState('loading')
    fallbackTimer.current = window.setTimeout(() => setFrameState('blocked'), 4_000)
    return () => window.clearTimeout(fallbackTimer.current)
  }, [source])

  const finishLoading = (state: 'loaded' | 'blocked') => {
    window.clearTimeout(fallbackTimer.current)
    setFrameState(state)
  }

  return (
    <div
      role="region"
      aria-label={pagesReportHeatmaps.preview}
      tabIndex={0}
      className="overflow-x-auto rounded-md bg-muted/40 p-3 focus-visible:ring-2 focus-visible:ring-ring"
    >
      <div className="mx-auto" style={{ width: `${width}px`, maxWidth: '100%' }}>
        {frameState === 'blocked' || source === '' ? (
          <div className="mb-3 rounded-md bg-muted/50 px-3 py-2 text-sm">
            <p className="font-medium">{pagesReportHeatmaps.blockedTitle}</p>
            <p className="mt-1 text-muted-foreground">
              {pagesReportHeatmaps.blockedBody}
            </p>
          </div>
        ) : null}
        <div
          aria-label={frameState === 'blocked' || source === '' ? pagesReportHeatmaps.pageOutline : undefined}
          className="relative overflow-hidden rounded-lg bg-background"
          style={{ width: `${width}px`, height: `${height}px` }}
        >
          {frameState !== 'blocked' && source !== '' ? (
            <iframe
              className="absolute inset-0 h-full border-0 bg-background"
              sandbox="allow-same-origin allow-scripts"
              src={source}
              style={{ width: `${width}px` }}
              title={pagesReportHeatmaps.livePreview(path)}
              onError={() => finishLoading('blocked')}
              onLoad={() => finishLoading('loaded')}
            />
          ) : (
            <div
              className="absolute inset-0 opacity-40"
              style={{
                backgroundImage:
                  'linear-gradient(to right, var(--border) 1px, transparent 1px), linear-gradient(to bottom, var(--border) 1px, transparent 1px)',
                backgroundSize: '40px 40px',
              }}
            />
          )}
          <ClickCanvas cells={cells} height={height} width={width} />
          {showScroll ? <ScrollOverlay bands={scrollBands} /> : null}
        </div>
      </div>
    </div>
  )
}

export function HeatmapsPage({ siteId, orgId, dateRange, device, path, onChange, toolbar }: HeatmapsPageProps) {
  const [scrollOverride, setScrollOverride] = useState<boolean>()
  const site = useHeatmapSite(siteId, orgId)
  const pages = useStats({
    siteId,
    dateRange,
    filters: [],
    metrics: ['pageviews'],
    dimensions: ['page'],
    orderBy: [{ column: 'pageviews', direction: 'desc' }],
    limit: 50,
  })
  const topPages = (pages.data?.rows ?? [])
    .map((row) => String(row.page ?? ''))
    .filter((page) => page !== '')
  const demo = site.data?.is_demo === true
  const showScroll = scrollOverride ?? demo
  const demoPath = demo && (topPages.find((page) => page === '/' || page === '/pricing') ?? '/')
  const selectedPath = path || demoPath || topPages[0] || ''
  const pageOptions = selectedPath !== '' && !topPages.includes(selectedPath)
    ? [selectedPath, ...topPages]
    : topPages
  const enabled = site.data?.heatmaps_enabled === true
  const generating = demo && site.data?.demo_ready === false && !site.data.demo_failed
  const report = useHeatmapReport(siteId, dateRange, selectedPath, device, enabled && !generating)

  if (site.isPending || generating) {
    return <Skeleton aria-label={pagesReportHeatmaps.loading} className="h-80 w-full" />
  }

  if (site.isError) {
    return <ErrorState level="page" detail={site.error?.detail} error={site.error} onRetry={() => void site.refetch()} />
  }

  if (!enabled) {
    return (
      <PageContainer>
        <PageHeader title={pagesReportHeatmaps.title} description={pagesReportHeatmaps.description} />
        <FeatureEmptyState kind="heatmaps" />
      </PageContainer>
    )
  }

  const query = selectedPath === '' ? pages : report
  const cells = report.data?.cells ?? []
  const scrollBands = report.data?.scroll_bands ?? []
  const totalClicks = report.data?.totals.clicks ?? 0
  const pageviews = report.data?.totals.pageviews_sampled ?? 0
  const host = site.data?.allowed_hosts[0] ?? ''
  // Without the scroll depth, one note is for both: the day from which on the map has everything.
  const scrollFrom = report.data?.scroll_available_from
  const detailsFrom = scrollFrom && [scrollFrom, report.data?.clicks_available_from ?? ''].sort().at(-1)

  return (
    <PageContainer>
      <PageHeader
        title={pagesReportHeatmaps.title}
        description={pagesReportHeatmaps.description}
        actions={
          <>
            {toolbar}
            <Button
              type="button"
              variant={showScroll ? 'secondary' : 'outline'}
              aria-pressed={showScroll}
              onClick={() => setScrollOverride(!showScroll)}
            >
              {pagesReportHeatmaps.scrollMap}
            </Button>
          </>
        }
      />
      <Card>
        <CardHeader>
          <CardTitle>{pagesReportHeatmaps.preview} <InfoTip label={pagesReportHeatmaps.previewTipLabel}>{pagesReportHeatmaps.previewTip}</InfoTip></CardTitle>
        </CardHeader>
        <CardContent className="flex flex-wrap items-end gap-4">
          <Field className="min-w-0 flex-1 basis-56">
            <FieldLabel htmlFor="heatmap-page">{pagesReportHeatmaps.page}</FieldLabel>
            <select
              id="heatmap-page"
              className="h-9 rounded-md border bg-background px-3 text-sm outline-none focus-visible:ring-2 focus-visible:ring-ring"
              disabled={selectedPath === ''}
              value={selectedPath}
              onChange={(event) => onChange({ device, path: event.target.value })}
            >
              {pageOptions.map((page) => <option key={page} value={page}>{page}</option>)}
            </select>
          </Field>
          <Tabs value={device} className="max-w-full">
            <TabsList className="max-w-full flex-wrap group-data-[orientation=horizontal]/tabs:h-auto" aria-label={pagesReportHeatmaps.device}>
              <TabsTrigger value="mobile" onClick={() => onChange({ device: 'mobile', path: selectedPath })}>{pagesReportHeatmaps.devices.mobile}</TabsTrigger>
              <TabsTrigger value="tablet" onClick={() => onChange({ device: 'tablet', path: selectedPath })}>{pagesReportHeatmaps.devices.tablet}</TabsTrigger>
              <TabsTrigger value="desktop" onClick={() => onChange({ device: 'desktop', path: selectedPath })}>{pagesReportHeatmaps.devices.desktop}</TabsTrigger>
            </TabsList>
          </Tabs>
          <p className="text-sm tabular-nums text-muted-foreground">{pagesReportHeatmaps.totals(totalClicks, pageviews)}</p>
        </CardContent>
      </Card>
      {cells.reduce((sum, cell) => sum + cell.clicks, 0) < totalClicks ? (
        <p className="rounded-md bg-muted px-3 py-2 text-sm" role="status">{pagesReportHeatmaps.busiestOnly}</p>
      ) : null}
      {detailsFrom ? <p className="rounded-md bg-muted px-3 py-2 text-sm text-muted-foreground" role="status">{dataErrors.common.rawRange(fmt.date(detailsFrom, 'UTC'))}</p>
        : report.data?.clicks_available_from ? <p className="rounded-md bg-muted px-3 py-2 text-sm text-muted-foreground" role="status">{pagesReportHeatmaps.clicksFrom(fmt.date(report.data.clicks_available_from, 'UTC'))}</p> : null}
      {query.isError ? (
        <ErrorState level="page" detail={query.error?.detail} error={query.error} onRetry={() => void query.refetch()} />
      ) : query.isPending || query.isLoading ? (
        <Skeleton aria-label={pagesReportHeatmaps.loadingReport} className="h-96 w-full" />
      ) : selectedPath === '' || (totalClicks === 0 && pageviews === 0) ? (
        <Empty>
          <EmptyHeader>
            <EmptyTitle>{pagesReportHeatmaps.emptyTitle}</EmptyTitle>
            <EmptyDescription>{pagesReportHeatmaps.emptyDescription}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : demo ? (
        <DemoPreview cells={cells} device={device} path={selectedPath} bands={showScroll && !scrollFrom ? scrollBands : []} />
      ) : (
        <Preview
          cells={cells}
          device={device}
          host={host}
          path={selectedPath}
          scrollBands={scrollBands}
          showScroll={showScroll && !scrollFrom}
        />
      )}
    </PageContainer>
  )
}
