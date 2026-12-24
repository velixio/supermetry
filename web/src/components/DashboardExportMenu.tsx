import { ApiProblem } from '@/lib/apiProblem'
import { isAnonymousDimensionAllowed } from '@/lib/tracking-policy'
import { useCapability } from '@/lib/authorization'
import { useState } from 'react'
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
import { downloadStatsCSV } from '@/lib/csv'
import type { StatsQuery } from '@/lib/stats'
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

export function DashboardExportMenu({ query, anonymous = false }: { query: StatsQuery; anonymous?: boolean }) {
  const canExport = useCapability('data.export')
  const [exporting, setExporting] = useState(false)
  const t = shellDashboard.exportMenu

  const exportCSV = async (option: ExportOption) => {
    if (!canExport) return
    if (anonymous && option.dimension !== 'page' && !isAnonymousDimensionAllowed(option.dimension)) return
    if (anonymous && option.dimension === 'page' && query.filters.length > 0) return
    setExporting(true)
    try {
      const limit = await downloadStatsCSV({
        ...query,
        dimensions: [option.dimension],
        metrics: [option.metric],
        ...(anonymous && option.dimension === 'page' ? { includeImported: false } : {}),
      })
      if (limit) toast.warning(t.limited(limit))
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
