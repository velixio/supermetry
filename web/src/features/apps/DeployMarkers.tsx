import { ReferenceLine } from 'recharts'

import { fmt } from '@/lib/format'
import { appsCore } from '@/messages/appsCore'

import type { AppDeployRow } from './api'
import { dayInZone } from './format'

export type DeployMarker = { key: number; day: string; label: string; title: string; early: boolean }

/** A date with a counter, such as `2026-11-20.1`, or a version, such as `v1.2.3-rc.1`. */
const VERSIONS = /\d{4}-\d\d-\d\d\.\d+|v?\d+(?:\.\d+)+[^\s()[\]]*/g

/** The most exact version in a text; of two equal ones the last. */
function versionIn(text: string): string | undefined {
  const parts = (version: string) => version.match(/^v?[\d.]+/)?.[0].split('.').length ?? 0
  return (text.match(VERSIONS) ?? []).reduce<string | undefined>((best, version) => best !== undefined && parts(best) > parts(version) ? best : version, undefined)
}

/** The version of a release such as `package@version+commit` or `Shop 1.2.3 (45)`, short enough for half of a chart on a phone.
 * A number in brackets counts only if there is no version outside them. The list below the chart has the full names. */
function shortLabel(release: string): string {
  const name = release.slice(release.lastIndexOf('@') + 1) || release
  const version = release.includes('@') && /^v?\d/.test(name) ? name : versionIn(name.replace(/\([^)]*\)|\[[^\]]*\]/g, ' ')) ?? versionIn(name) ?? name
  return version.length > 11 ? `${version.slice(0, 10)}…` : version
}

/** One marker per deploy whose local day is one of the chart's days; deploys outside the plotted range are dropped. */
export function deployMarkers(deploys: readonly AppDeployRow[], timezone: string, days: readonly string[]): DeployMarker[] {
  const plotted = new Set(days)
  return deploys.flatMap((deploy) => {
    const day = dayInZone(deploy.at, timezone)
    if (!plotted.has(day)) return []
    const detail = [deploy.environment, deploy.name].filter(Boolean).join(' · ')
    return [{ key: deploy.id, day, label: shortLabel(deploy.release), title: detail ? `${deploy.release} (${detail})` : deploy.release, early: days.indexOf(day) < days.length / 2 }]
  })
}

/** The label points to the middle of the chart, away from the numbers of the axis. The later half has its labels one
 * line lower, so that two deploys around the middle do not cover each other. The chart needs dir="ltr", or right-to-left
 * pages turn the versions round.
 * Recharts children: spread the result into a chart whose x axis is the day string. */
export function deployReferenceLines(markers: readonly DeployMarker[], yAxisId?: string) {
  return markers.map((marker) => (
    <ReferenceLine key={marker.key} x={marker.day} yAxisId={yAxisId} stroke="var(--chart-5)" strokeDasharray="4 3" ifOverflow="visible" label={{ value: marker.label, position: marker.early ? 'insideTopLeft' : 'insideTopRight', dy: marker.early ? 0 : 12, fontSize: 10 }} />
  ))
}

/** Text list of the same markers, for readers who cannot hover the chart. */
export function DeployList({ deploys, timezone }: { deploys: readonly AppDeployRow[]; timezone: string }) {
  if (deploys.length === 0) return null
  return (
    <ul className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground" aria-label={appsCore.deploys.listLabel}>
      {deploys.map((deploy) => (
        <li key={deploy.id} className="wrap-anywhere">
          <span aria-hidden className="me-1 inline-block h-3 w-0.5 bg-chart-5 align-middle" />
          <span className="font-medium text-foreground">{deploy.release}</span> {fmt.date(deploy.at, timezone)}
          {deploy.environment ? ` · ${deploy.environment}` : ''}
          {deploy.name ? ` · ${deploy.name}` : ''}
        </li>
      ))}
    </ul>
  )
}
