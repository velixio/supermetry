import { Bar, CartesianGrid, ComposedChart, Line, ReferenceLine, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'

import { currentBucketKey } from '@/lib/chart'
import { fmt } from '@/lib/format'
import { activeLocale } from '@/lib/i18n/intl'
import { mainGithubStars } from '@/messages/mainGithubStars'
import type { StarsAnnotation, StarsGranularity, StarsPoint } from './githubStarsApi'
import { ScreenReaderTable } from '@/components/ScreenReaderTable'

/** The hour, day or month of an instant in the zone of the buckets, as text. */
function wallClock(time: number, granularity: StarsGranularity, timeZone: string): string {
  const key = currentBucketKey(granularity === 'hour' ? 'hour' : 'day', new Date(time), timeZone)
  return granularity === 'month' ? key.slice(0, 7) : key
}

/** The bucket (its `bucket` string) an annotation falls in, or undefined when it is outside the shown range. */
export function markerBucket(points: StarsPoint[], granularity: StarsGranularity, at: string, timeZone: string): string | undefined {
  const time = Date.parse(at)
  if (Number.isNaN(time) || points.length === 0) return undefined
  for (let i = points.length - 1; i >= 0; i--) {
    const start = Date.parse(points[i].bucket)
    if (time >= start) {
      // A bucket ends where the next one starts. Its length is not fixed: a day can have 23 or 25 hours.
      const inside = i + 1 < points.length || wallClock(time, granularity, timeZone) === wallClock(start, granularity, timeZone)
      return inside ? points[i].bucket : undefined
    }
  }
  return undefined
}

export function bucketLabel(bucket: string, granularity: StarsGranularity, timeZone?: string) {
  // The bucket carries its own offset; format the wall clock of the configured zone, not the browser's.
  const options: Intl.DateTimeFormatOptions = granularity === 'hour'
    ? { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit', timeZone }
    : granularity === 'month'
      ? { month: 'short', year: 'numeric', timeZone }
      : { month: 'short', day: 'numeric', timeZone }
  return new Date(bucket).toLocaleString(activeLocale(), options)
}

/** Tokens of the marker line; StarsChart.test.tsx checks them. */
export const markerColors = { line: 'var(--foreground)', edge: 'var(--background)' }

type Props = {
  points: StarsPoint[]
  granularity: StarsGranularity
  timeZone: string
  annotations: StarsAnnotation[]
}

/** Gained and lost bars with the cumulative total line. The table below is the accessible form of the chart. */
export function StarsChart({ points, granularity, timeZone, annotations }: Props) {
  const rows = points.map((point) => ({ ...point, lostBelow: -point.lost }))
  const markers = annotations.flatMap((annotation) => {
    const bucket = markerBucket(points, granularity, annotation.at, timeZone)
    return bucket ? [{ id: annotation.id, label: annotation.label, bucket }] : []
  })
  const quiet = points.every((point) => point.gained === 0 && point.lost === 0)
  return (
    <div className="flex min-w-0 flex-col gap-3">
      {quiet ? <p className="text-sm text-muted-foreground">{mainGithubStars.noData}</p> : null}
      <div role="img" aria-label={mainGithubStars.chartLabel} className="h-64 w-full min-w-0">
        <ResponsiveContainer width="100%" height="100%">
          <ComposedChart data={rows} margin={{ top: 16, right: 8, bottom: 0, left: 0 }} stackOffset="sign">
            <CartesianGrid yAxisId="change" vertical={false} stroke="var(--border)" strokeDasharray="3 3" />
            <XAxis dataKey="bucket" tickFormatter={(value: string) => bucketLabel(value, granularity, timeZone)} minTickGap={32} tickMargin={6} fontSize={12} />
            <YAxis yAxisId="change" allowDecimals={false} width={36} fontSize={12} />
            <YAxis yAxisId="total" orientation="right" allowDecimals={false} width={44} fontSize={12} domain={['auto', 'auto']} />
            <Tooltip labelFormatter={(value) => bucketLabel(String(value), granularity, timeZone)} formatter={(value, name) => [fmt.full(Math.abs(Number(value))), name]} />
            <Bar yAxisId="change" dataKey="gained" name={mainGithubStars.gained} stackId="change" fill="var(--chart-3)" />
            <Bar yAxisId="change" dataKey="lostBelow" name={mainGithubStars.lost} stackId="change" fill="var(--destructive)" />
            <Line yAxisId="total" dataKey="cumulative" name={mainGithubStars.cumulative} type="monotone" stroke="var(--chart-1)" strokeWidth={2} dot={false} />
            {/* The line stands on the page and on bars, and no one color is clear on both, so it has an edge in the color of the page. */}
            {markers.flatMap((marker) => [
              <ReferenceLine key={`${marker.id}-edge`} yAxisId="change" x={marker.bucket} stroke={markerColors.edge} strokeWidth={4} ifOverflow="extendDomain" />,
              <ReferenceLine key={marker.id} yAxisId="change" x={marker.bucket} stroke={markerColors.line} strokeWidth={2} strokeDasharray="6 3" ifOverflow="extendDomain" />,
            ])}
          </ComposedChart>
        </ResponsiveContainer>
      </div>
      <ul className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground" aria-hidden="true">
        <li className="flex items-center gap-1"><span className="size-2.5 rounded-sm" style={{ background: 'var(--chart-3)' }} />{mainGithubStars.gained}</li>
        <li className="flex items-center gap-1"><span className="size-2.5 rounded-sm" style={{ background: 'var(--destructive)' }} />{mainGithubStars.lost}</li>
        <li className="flex items-center gap-1"><span className="size-2.5 rounded-sm" style={{ background: 'var(--chart-1)' }} />{mainGithubStars.cumulative}</li>
      </ul>
      <ScreenReaderTable>
        <caption>{mainGithubStars.chartTable}</caption>
        <thead><tr><th scope="col">{mainGithubStars.bucket}</th><th scope="col">{mainGithubStars.gained}</th><th scope="col">{mainGithubStars.lost}</th><th scope="col">{mainGithubStars.cumulative}</th></tr></thead>
        <tbody>
          {points.map((point) => {
            const marked = markers.filter((marker) => marker.bucket === point.bucket)
            return (
              <tr key={point.bucket}>
                <th scope="row">{bucketLabel(point.bucket, granularity, timeZone)}{marked.map((marker) => ` · ${mainGithubStars.annotationMarker(marker.label)}`)}</th>
                <td>{point.gained}</td><td>{point.lost}</td><td>{point.cumulative}</td>
              </tr>
            )
          })}
        </tbody>
      </ScreenReaderTable>
    </div>
  )
}
