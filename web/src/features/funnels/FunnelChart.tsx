import { Fragment } from 'react'
import { fmt } from '@/lib/format'
import { ScreenReaderTable } from '@/components/ScreenReaderTable'
import { pagesReportFunnels } from '@/messages/pagesReportFunnels'

type ChartStep = { label: string; count: number }

export function FunnelChart({ steps, countLabel }: { steps: ChartStep[]; countLabel: 'Sessions' | 'Visitors' | 'Installs' }) {
  const maximum = Math.max(0, ...steps.map((step) => step.count))
  const count = pagesReportFunnels.chart.counts[countLabel]

  return (
    <section aria-label={pagesReportFunnels.chart.label} className="flex flex-col gap-3">
      <div className="grid grid-cols-[minmax(0,1fr)_fit-content(55%)] items-center gap-x-3 gap-y-2" aria-hidden="true">
        {steps.map((step, index) => {
          const previous = steps[index - 1]?.count
          const conversion = previous && previous > 0 ? (step.count / previous) * 100 : 100
          const width = maximum > 0 ? Math.max(4, (step.count / maximum) * 100) : 4
          return (
            <Fragment key={`${step.label}:${index}`}>
              <div className="relative min-w-0 overflow-hidden rounded-md bg-muted/40 px-3 py-2">
                <span className="absolute inset-y-0 inset-s-0 bg-chart-1/15" style={{ width: `${width}%` }} />
                <span className="relative block truncate text-sm" title={step.label}><bdi>{step.label}</bdi></span>
              </div>
              <div className="min-w-0 text-end wrap-anywhere tabular-nums">
                <strong className="block text-sm">{fmt.number(step.count)}</strong>
                {index > 0 ? (
                  <span className="text-xs text-muted-foreground">
                    {fmt.percent(conversion)} · {pagesReportFunnels.chart.dropOff(fmt.percent(100 - conversion))}
                  </span>
                ) : null}
              </div>
            </Fragment>
          )
        })}
      </div>
      <ScreenReaderTable>
        <caption>{count.caption}</caption>
        <thead><tr><th>{pagesReportFunnels.chart.step}</th><th>{count.label}</th><th>{pagesReportFunnels.chart.conversion}</th><th>{pagesReportFunnels.chart.dropOffColumn}</th></tr></thead>
        <tbody>
          {steps.map((step, index) => {
            const previous = steps[index - 1]?.count
            const conversion = previous && previous > 0 ? (step.count / previous) * 100 : 100
            return <tr key={`${step.label}:table:${index}`}><th>{step.label}</th><td>{step.count}</td><td>{fmt.percent(conversion)}</td><td>{index > 0 ? pagesReportFunnels.chart.dropOff(fmt.percent(100 - conversion)) : '—'}</td></tr>
          })}
        </tbody>
      </ScreenReaderTable>
    </section>
  )
}
