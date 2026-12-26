import { expect, it } from 'vitest'

const files = import.meta.glob<string>('../features/**/*.tsx', { query: '?raw', import: 'default', eager: true })

/** These write a day of a moment without a line for its zone. */
const allowed: Record<string, string> = {
  'apps/DeployMarkers.tsx': 'the overview and the page of a release have the line',
  'settings/keys/ApiKeysPage.tsx': 'API keys end at the start of a date in UTC',
  'settings/keys/KeyDetailsSheet.tsx': 'API keys end at the start of a date in UTC',
  'settings/ReportsPage.tsx': 'the schedule above the day names the zone',
  'sites/SitesOverview.tsx': 'every project of the list has a zone of its own',
}

// The fields of the server for moments end with _at; the days of apps go through dayInZone.
const day = /\b(fmt\.date\([\w.]+_at\b|dayInZone\()/

it('a page that cuts a day from a moment names the zone', () => {
  const pages = Object.entries(files).filter(([file, code]) => !file.includes('.test.') && day.test(code))
  expect(pages.length).toBeGreaterThan(8)
  const silent = pages.filter(([, code]) => !/<(TimesIn|OtherZone) /.test(code)).map(([file]) => file.replace('../features/', ''))
  expect(silent.filter((file) => !(file in allowed))).toEqual([])
})
