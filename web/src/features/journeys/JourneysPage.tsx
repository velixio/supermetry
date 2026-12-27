import type { ComponentProps, ReactNode } from 'react'
import { PageContainer } from '@/components/PageContainer'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'
import { PageHeader } from '@/components/PageHeader'
import { ErrorState } from '@/components/ErrorState'
import { Skeleton } from '@/components/ui/skeleton'
import type { Filter } from '@/lib/search'
import { useStats } from '@/lib/stats'
import { mainJourneys } from '@/messages/mainJourneys'

import { useJourneyReport } from './api'
import { JourneyControls } from './JourneyControls'
import { JourneyFlow } from './JourneyFlow'
import type { JourneyDirection } from './types'

const t = mainJourneys

type JourneysPageProps = {
  siteId: number
  dateRange: { from: string; to: string }
  filters: Filter[]
  direction: JourneyDirection
  path: string
  steps: number
  app?: boolean
  onControlsChange: (value: { direction: JourneyDirection; path: string; steps: number }) => void
  /** Filter and date controls, placed in the page header row. */
  toolbar?: ReactNode
}

type WebControlsProps = Pick<JourneysPageProps, 'siteId' | 'dateRange' | 'filters'> & Omit<ComponentProps<typeof JourneyControls>, 'topPages'>

function WebJourneyControls({ siteId, dateRange, filters, ...controls }: WebControlsProps) {
  const pages = useStats({
    siteId,
    dateRange,
    filters,
    metrics: ['visitors'],
    dimensions: ['page'],
    orderBy: [{ column: 'visitors', direction: 'desc' }],
    limit: 10,
  })
  const topPages = (pages.data?.rows ?? [])
    .map((row) => String(row.page ?? ''))
    .filter((page) => page !== '')
  return <JourneyControls {...controls} topPages={topPages} />
}

export function JourneysPage({
  siteId,
  dateRange,
  filters,
  direction,
  path,
  steps,
  app = false,
  onControlsChange,
  toolbar,
}: JourneysPageProps) {
  const report = useJourneyReport(siteId, dateRange, filters, direction, path, steps)
  const controls = { direction, path, steps, onChange: onControlsChange }

  return (
    <PageContainer>
      <PageHeader title={t.title} description={app ? 'Follow the screens installs viewed in sequence. Repeated consecutive screen views are collapsed.' : t.description} actions={toolbar} />
      {app ? <JourneyControls {...controls} topPages={[]} /> : (
        <WebJourneyControls {...controls} siteId={siteId} dateRange={dateRange} filters={filters} />
      )}
      {report.isError ? (
        <ErrorState level="page" detail={report.error?.detail} error={report.error} onRetry={() => void report.refetch()} />
      ) : report.isPending || report.isLoading ? (
        <div aria-label={t.loading} className="flex flex-col gap-3 rounded-lg bg-card p-4">
          <Skeleton className="h-16 w-full" />
          <Skeleton className="h-16 w-4/5" />
          <Skeleton className="h-16 w-3/5" />
        </div>
      ) : !report.data || report.data.nodes.length === 0 ? (
        <FeatureEmptyState kind="journeys" />
      ) : (
        <JourneyFlow links={report.data.links} nodes={report.data.nodes} />
      )}
    </PageContainer>
  )
}
