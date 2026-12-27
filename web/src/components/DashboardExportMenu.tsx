import { ApiProblem } from '@/lib/apiProblem'
import { isAnonymousDimensionAllowed } from '@/lib/tracking-policy'
import { useCapability } from '@/lib/authorization'
import { useRef, useState } from 'react'
import { DownloadIcon } from 'lucide-react'
import { toast } from 'sonner'

import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { useDashboards } from '@/features/dashboards/api'
import { dashboardFilters } from '@/features/dashboards/layout'
import { downloadStatsCSV } from '@/lib/csv'
import { fmt } from '@/lib/format'
import type { StatsQuery } from '@/lib/stats'
import { en } from '@/messages/en'
import { shellDashboard } from '@/messages/shellDashboard'

type ExportOption = {
  dimension: keyof typeof shellDashboard.exportMenu.options
  metric: StatsQuery['metrics'][number]
}

const exportOptions: ExportOption[] = [
  { dimension: 'time', metric: 'visitors' },
  { dimension: 'page', metric: 'visitors' },
  { dimension: 'entry', metric: 'visitors' },
  { dimension: 'exit', metric: 'visitors' },
  { dimension: 'source', metric: 'visitors' },
  { dimension: 'utm_source', metric: 'visitors' },
  { dimension: 'country', metric: 'visitors' },
  { dimension: 'region', metric: 'visitors' },
  { dimension: 'city', metric: 'visitors' },
  { dimension: 'browser', metric: 'visitors' },
  { dimension: 'os', metric: 'visitors' },
  { dimension: 'device', metric: 'visitors' },
  { dimension: 'event', metric: 'events' },
]

type ExportProps = { query: StatsQuery; anonymous?: boolean }

export function DashboardExportMenu({ dashboardId, ...props }: ExportProps & { dashboardId?: number }) {
  return dashboardId === undefined ? <ExportMenu {...props} /> : <SavedDashboardExport {...props} dashboardId={dashboardId} />
}

function SavedDashboardExport({ dashboardId, query, anonymous }: ExportProps & { dashboardId: number }) {
  const dashboards = useDashboards(query.siteId)
  const layout = dashboards.data?.find((item) => item.id === dashboardId)?.layout
  if (!layout || dashboards.isError) return null
  return <ExportMenu anonymous={anonymous} query={{ ...query, filters: dashboardFilters(layout, query.filters) }} />
}

function ExportMenu({ query, anonymous = false }: ExportProps) {
  const canExport = useCapability('data.export')
  const [exporting, setExporting] = useState(false)
  // The notice about the last file, which the next export removes.
  const notice = useRef<string | number>(undefined)
  const t = shellDashboard.exportMenu

  const exportCSV = async (option: ExportOption) => {
    if (!canExport) return
    if (anonymous && option.dimension !== 'page' && !isAnonymousDimensionAllowed(option.dimension)) return
    if (anonymous && option.dimension === 'page' && query.filters.length > 0) return
    setExporting(true)
    if (notice.current !== undefined) toast.dismiss(notice.current)
    notice.current = undefined
    try {
      const limit = await downloadStatsCSV({
        ...query,
        dimensions: [option.dimension],
        metrics: [option.metric],
        ...(anonymous && option.dimension === 'page' ? { includeImported: false } : {}),
      })
      if (limit) {
        notice.current = toast.warning(t.limited(fmt.full(limit)), {
          duration: Infinity,
          action: { label: en.common.close, onClick: () => {} },
        })
      }
    } catch (problem) {
      toast.error(problem instanceof ApiProblem ? problem.message : t.failed)
    } finally {
      setExporting(false)
    }
  }

  if (!canExport) return null
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button className="text-muted-foreground hover:text-foreground max-sm:size-11" size="icon" title={t.exportCsv} type="button" variant="ghost" disabled={exporting}>
          <DownloadIcon aria-hidden="true" />
          <span className="sr-only">{exporting ? t.exporting : t.exportCsv}</span>
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {anonymous ? <p className="max-w-64 px-2 py-1.5 text-xs text-muted-foreground">{t.safeOnly}</p> : null}
        <DropdownMenuGroup>
          {exportOptions.filter((option) => !anonymous || isAnonymousDimensionAllowed(option.dimension) || option.dimension === 'page').map((option) => (
            <DropdownMenuItem
              key={option.dimension}
              disabled={exporting || (anonymous && option.dimension === 'page' && query.filters.length > 0)}
              onSelect={() => void exportCSV(option)}
            >
              {anonymous && option.dimension === 'page' ? t.verifiedPages : t.options[option.dimension]}
            </DropdownMenuItem>
          ))}
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
