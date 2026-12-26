import { expect, it } from 'vitest'

const files = import.meta.glob<string>('../features/**/*.tsx', { query: '?raw', import: 'default', eager: true })

/** These write a day or time without a line for its zone. */
const allowed: Record<string, string> = {
  'apps/DeployMarkers.tsx': 'the overview and the page of a release have the line',
  'apps/IssueActivity.tsx': 'the page of the issue has the line',
  'apps/IssueComments.tsx': 'the page of the issue has the line',
  'apps/IssueEvents.tsx': 'the page of the issue has the line',
  'apps/IssueWorkflow.tsx': 'the page of the issue has the line',
  'apps/alerts/IncidentList.tsx': 'the notification history has the line',
  'github-stars/StarsRepos.tsx': 'the panel names the zone of the repository',
  'sessions/TimelineItem.tsx': 'the page of the session has the line',
  'settings/keys/ApiKeysPage.tsx': 'the text says UTC',
  'settings/ReportsPage.tsx': 'the schedule above the day names the zone',
  'sites/SitesOverview.tsx': 'every project of the list has a zone of its own',
}

// The fields of the server for moments end with _at; those of apps and alerts go through a function that
// ends with InZone.
const moment = /\b(fmt\.date\(\s*[\w.]+_at\b|fmt\.dateTime\(|(day|time|minute|format)InZone\()/

it('a page that writes the day or time of a moment names the zone', () => {
  const pages = Object.entries(files).filter(([file, code]) => !file.includes('.test.') && moment.test(code))
  expect(pages.length).toBeGreaterThan(8)
  const silent = pages.filter(([, code]) => !/<(TimesIn|OtherZone)\b/.test(code)).map(([file]) => file.replace('../features/', ''))
  // Equal, so that an exception that is no longer needed goes.
  expect(silent.sort()).toEqual(Object.keys(allowed).sort())
})

it.each([
  'apps/FeedbackPage.tsx', 'apps/performance/TraceWaterfall.tsx', 'obs/logs/LogSearch.tsx', 'obs/metrics/MetricExplorer.tsx',
])('%s names the zone of the times that its parts write', (file) => {
  expect(files[`../features/${file}`]).toMatch(/<OtherZone\b/)
})
