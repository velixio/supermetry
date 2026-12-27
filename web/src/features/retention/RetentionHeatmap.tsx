import { rampStep } from '@/features/map/rampStep'
import { fmt } from '@/lib/format'

import type { RetentionCohort } from './types'
import { pagesReportRetention } from '@/messages/pagesReportRetention'

function cellLabel(count: number, size: number, installs: boolean): string {
  const percentage = size > 0 ? (count / size) * 100 : 0
  return (installs ? pagesReportRetention.heatmap.installCell : pagesReportRetention.heatmap.cell)(count, fmt.percent(percentage))
}

export function RetentionHeatmap({
  cohorts,
  identityWindow,
  interval,
  to,
}: {
  cohorts: RetentionCohort[]
  identityWindow: string
  to: string
  interval: 'day' | 'week' | 'month'
}) {
  const text = pagesReportRetention.heatmap
  // Profiles and installs are recognised on later days; anonymous visitors only within a day.
  const installs = identityWindow === 'install'
  const acrossDays = installs || identityWindow === 'profile'
  const end = Date.parse(to)
  const rows = cohorts.map((cohort) => {
    if (!acrossDays) return cohort
    const start = new Date(cohort.start)
    const retained = cohort.retained.filter((_, index) => {
      const period = new Date(start)
      if (interval === 'month') period.setUTCMonth(start.getUTCMonth() + index)
      else period.setUTCDate(start.getUTCDate() + index * (interval === 'week' ? 7 : 1))
      return period.getTime() <= end
    })
    return { ...cohort, retained }
  })
  const columns = Math.max(0, ...rows.map((row) => row.retained.length))
  const title = installs ? text.installTitle : acrossDays ? text.profileTitle : text.anonymousTitle

  return (
    <section className="flex min-w-0 flex-col gap-4">
      <div className="rounded-md bg-muted/50 px-3 py-2 text-sm">
        <p className="font-medium">{title}</p>
        <p className="text-muted-foreground">
          {installs ? text.installNote : acrossDays ? text.profileNote : text.anonymousNote}
        </p>
      </div>
      <div className="min-w-0 overflow-x-auto rounded-lg bg-card" tabIndex={0}>
        <table aria-label={title} className="w-full border-collapse text-sm">
          <thead>
            <tr className="text-start">
              <th className="px-3 py-2 font-medium">{pagesReportRetention.heatmap.cohort}</th>
              <th className="px-3 py-2 text-end font-medium">{pagesReportRetention.heatmap.size}</th>
              {Array.from({ length: columns }, (_, index) => (
                <th className="min-w-28 px-3 py-2 text-center font-medium" key={index}>
                  {acrossDays ? pagesReportRetention.heatmap.period[interval](index) : index === 0 ? pagesReportRetention.heatmap.firstSession : pagesReportRetention.heatmap.returnN(index)}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((cohort) => (
              <tr key={cohort.start}>
                <th scope="row" className="whitespace-nowrap px-3 py-2 text-start font-medium">{fmt.date(cohort.start, 'UTC')}</th>
                <td className="px-3 py-2 text-end tabular-nums">{fmt.number(cohort.size)}</td>
                {Array.from({ length: columns }, (_, index) => {
                  const count = cohort.retained[index]
                  if (count === undefined) return <td className="px-3 py-2 text-center text-muted-foreground" key={index}>—</td>
                  const percentage = cohort.size > 0 ? (count / cohort.size) * 100 : 0
                  // Spread small return rates across more steps while keeping the foreground readable.
                  const opacity = rampStep(Math.sqrt(count), Math.sqrt(cohort.size)) * 8
                  return (
                    <td
                      aria-label={cellLabel(count, cohort.size, installs)}
                      className="px-3 py-2 text-center tabular-nums"
                      key={index}
                      style={opacity ? { backgroundColor: `color-mix(in srgb, var(--chart-1) ${opacity}%, var(--card))` } : undefined}
                    >
                      <span className="block font-medium">{fmt.percent(percentage)}</span>
                      <span className="block text-xs">{fmt.number(count)}</span>
                    </td>
                  )
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  )
}
