import { execFileSync } from 'node:child_process'

import { expect, test, type Owner } from './fixtures'

const DAY = 24 * 60 * 60 * 1000

function databaseURL(owner: Owner) {
  if (!/^supermetry_e2e_\d+$/.test(owner.schema)) throw new Error('Expected an isolated synthetic schema')
  const dsn = new URL(process.env.SUPERMETRY_TEST_DSN!)
  dsn.searchParams.set('options', `-csearch_path=${owner.schema}`)
  return dsn.toString()
}

test('app project: product screens feed the Users page (DAU 1 today, MAU 4)', async ({ page, owner, baseURL }) => {
  test.setTimeout(90_000)
  await owner.login(page, `/app/${owner.orgSlug}/sites`)
  const created = await page.request.post('/api/private/sites', {
    headers: owner.apiHeaders,
    data: { name: 'Desk app', kind: 'app', timezone: 'UTC', retention_days: 365 },
  })
  expect(created.status(), await created.text()).toBe(201)
  const site = await created.json()

  const keyResponse = await page.request.post(`/api/private/sites/${site.id}/ingest-keys`, { headers: owner.apiHeaders })
  expect(keyResponse.status(), await keyResponse.text()).toBe(201)
  const { key } = await keyResponse.json()

  // One install today, three on earlier days within the last week: DAU 1 for today, MAU 4.
  const now = Date.now()
  const events = [0, 1, 2, 3].map((daysAgo, index) => ({
    id: `evt-product-${index}`,
    ts: now - daysAgo * DAY - (daysAgo === 0 ? 1000 : 0),
    kind: 'screen',
    screen: 'Home',
    release: '1.0.0',
    platform: 'ios',
    install_id: `install-product-${index}`,
  }))
  const intake = await page.request.post('/api/public/v1/app-events', {
    headers: { 'X-Supermetry-Key': key },
    data: { site: site.public_id, events },
  })
  expect(intake.status(), await intake.text()).toBe(202)

  // Earlier days are counted by a job that runs every 10 minutes. The command does the same at once.
  // The test data can hold web visits of September under the id of this project; they have no release.
  const stored = () => execFileSync('psql', [databaseURL(owner), '-At', '-v', 'ON_ERROR_STOP=1', '-c',
    `select count(*) from events where site_id = ${Number(site.id)} and props->>'$release' = '1.0.0'`], { stdio: ['ignore', 'pipe', 'pipe'] }).toString().trim()
  await expect.poll(stored, { timeout: 20_000 }).toBe('4')
  execFileSync('../bin/supermetry', ['recompute-rollups'], {
    stdio: ['ignore', 'pipe', 'pipe'],
    timeout: 45_000,
    env: {
      ...process.env,
      SUPERMETRY_DATABASE_URL: databaseURL(owner),
      SUPERMETRY_BASE_URL: baseURL,
      SUPERMETRY_SECRET_KEY: Buffer.alloc(32, 'e').toString('base64'),
      SUPERMETRY_SITES_FILE: process.env.SUPERMETRY_E2E_SITES_FILE,
    },
  })

  await page.goto(`/app/${owner.orgSlug}/${site.slug}/users`)
  await expect(page.getByRole('heading', { name: 'Sessions & users' })).toBeVisible()
  const tiles = page.getByLabel('Active installs', { exact: true })
  const value = (label: string) => tiles.locator('section', { hasText: label }).getByRole('heading')
  await expect(async () => {
    await page.reload()
    await expect(value('DAU (latest day)')).toHaveText('1')
    await expect(value('MAU')).toHaveText('4')
  }).toPass({ timeout: 15_000 })

  await page.getByRole('tab', { name: 'Platform' }).click()
  await expect(page.getByRole('table', { name: 'Adoption by platform' })).toContainText('ios')
})
