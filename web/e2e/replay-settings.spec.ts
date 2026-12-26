import { spawn, execFileSync, type ChildProcess } from 'node:child_process'
import { once } from 'node:events'
import { mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { gunzipSync } from 'node:zlib'

import { expect, test, type Page } from '@playwright/test'

// The settings of a project change while a page is recorded. The test has a server, a schema and a folder
// of its own, so that it can look at the stored file.
const port = Number(process.env.SUPERMETRY_E2E_PORT) + 41
const server = `http://127.0.0.1:${port}`
const schema = `supermetry_e2e_settings_${port}`
const dsn = process.env.SUPERMETRY_TEST_DSN!
const site = 'settings0001'
const asking = { auto: 'settings0002', always: 'settings0003' }

let folder = ''
let running: ChildProcess | undefined

const psql = (...args: string[]) => execFileSync('psql', [dsn, '-qAt', '-v', 'ON_ERROR_STOP=1', '-v', `schema=${schema}`, ...args], { encoding: 'utf8' }).trim()
const query = (sql: string) => psql('-c', `set search_path=${schema}`, '-c', sql)

function environment() {
  const own = new URL(dsn)
  own.searchParams.set('options', `-csearch_path=${schema}`)
  return {
    ...process.env,
    SUPERMETRY_DATABASE_URL: own.toString(),
    SUPERMETRY_BASE_URL: server,
    SUPERMETRY_LISTEN: `127.0.0.1:${port}`,
    SUPERMETRY_SECRET_KEY: Buffer.alloc(32, 'e').toString('base64'),
    SUPERMETRY_DATA_DIR: folder,
    SUPERMETRY_REPLAY_ENABLED: 'true',
    SUPERMETRY_TRACKING_MODE: 'identified',
    SUPERMETRY_SITES_FILE: '',
  }
}

async function start() {
  running = spawn('../bin/supermetry', ['serve'], { env: environment(), stdio: 'ignore' })
  await expect.poll(async () => (await fetch(`${server}/readyz`).catch(() => undefined))?.ok, { timeout: 60_000 }).toBe(true)
}

async function stop(signal: 'SIGKILL') {
  const ended = once(running!, 'exit')
  running!.kill(signal)
  await ended
}

type Recorded = { type: number }

/** The parts of the only recording file of a project, in the order in which they were stored. */
function recording(project = site): { text: string; events: Recorded[] } {
  const own = `replay/${query(`select id from sites where public_id='${project}'`)}/`
  const files = readdirSync(path.join(folder, 'replay'), { recursive: true, encoding: 'utf8' }).filter((name) => name.startsWith(own) && /\/\d+\.gz$/.test(name))
  expect(files.length, files.join()).toBeLessThanOrEqual(1)
  if (!files.length) return { text: '', events: [] }
  const text = gunzipSync(readFileSync(path.join(folder, 'replay', files[0]!))).toString()
  return { text, events: text.trim().split('\n').map((line) => JSON.parse(line) as Recorded) }
}

/** Lets the page live until the condition is met. The recorder sends every ten seconds. */
async function live(page: Page, condition: () => boolean) {
  await expect(async () => {
    await page.clock.runFor(2_000)
    expect(condition()).toBe(true)
  }).toPass({ timeout: 30_000, intervals: [100] })
}

test.beforeAll(() => {
  folder = mkdtempSync(path.join(tmpdir(), 'supermetry-settings-'))
  psql('-f', 'e2e/drop-schema.sql', '-c', `create schema ${schema}`)
  execFileSync('../bin/supermetry', ['migrate'], { env: environment(), stdio: 'ignore' })
  query(`with org as (insert into orgs(name,slug) values ('Settings','settings') returning id),
project(public_id,name) as (values ('${site}','Settings'),('${asking.auto}','Automatic'),('${asking.always}','Always'))
insert into sites(org_id,public_id,name,timezone,retention_class,allowed_hosts,settings)
select id,public_id,project.name,'UTC',30,array['127.0.0.1'],'{"replay":{"enabled":true,"mask":false,"sample_rate":100}}' from org, project`)
  query(`update sites set settings=jsonb_set(settings,'{replay,consent}','"always"') where public_id='${asking.always}'`)
})

test.afterAll(async () => {
  if (running && running.exitCode === null && running.signalCode === null) await stop('SIGKILL')
  psql('-f', 'e2e/drop-schema.sql')
  if (folder) rmSync(folder, { recursive: true })
})

test('a page that stays open is recorded with the new settings after masking was switched on, and quiet after it was switched off', async ({ page }) => {
  test.setTimeout(180_000)
  if (!running) await start()
  const statuses: number[] = []
  let starts = 0
  page.on('request', (request) => { if (/\/(api\/replay\/start|s)$/.test(new URL(request.url()).pathname)) starts += 1 })
  page.on('response', (response) => { if (/\/(api\/replay\/chunk|c)$/.test(new URL(response.url()).pathname)) statuses.push(response.status()) })
  await page.addInitScript(() => Object.defineProperty(navigator, 'webdriver', { get: () => false }))
  await page.clock.install()
  await page.route(`${server}/shop`, (route) => route.fulfill({
    contentType: 'text/html',
    body: `<!doctype html><title>Shop</title><p id="text">first-text</p><input aria-label="Name"><script src="/js/${site}.js" data-site="${site}" data-allow-localhost></script>`,
  }))
  const show = (text: string) => page.locator('#text').evaluate((node, value) => { node.textContent = value }, text)
  await page.goto(`${server}/shop`)
  await live(page, () => recording().text.includes('first-text'))

  query(`update sites set settings=jsonb_set(settings,'{replay,mask}','true')`)
  // The server reads the projects again every 30 seconds. Until then it takes parts under the old settings.
  await page.waitForTimeout(35_000)
  await show('second-text')
  await page.getByLabel('Name').press('a') // someone is there
  await expect(async () => {
    await page.clock.runFor(2_000)
    expect(statuses).toContain(403)
  }).toPass({ timeout: 30_000, intervals: [100] })
  const before = recording()
  expect(before.text).not.toContain('second-text')

  await show('third-text')
  await live(page, () => recording().events.length > before.events.length)
  await show('fourth-text')
  const known = recording().events.length
  await page.getByLabel('Name').press('b')
  await live(page, () => recording().events.length > known)
  const after = recording()
  expect(after.text.startsWith(before.text)).toBe(true)
  // It begins with the page itself, and all of it is masked.
  expect(after.events.slice(before.events.length, before.events.length + 2).map((event) => event.type)).toEqual([4, 2])
  expect(after.text).not.toMatch(/second-text|third-text|fourth-text/)
  expect(after.text.slice(before.text.length)).not.toContain('first-text')
  expect(statuses.filter((status) => status === 403)).toHaveLength(1)

  // Masking is switched off again. This page load has been recorded with masking, so it stays quiet.
  query(`update sites set settings=jsonb_set(settings,'{replay,mask}','false')`)
  await page.waitForTimeout(35_000)
  await show('fifth-text')
  await page.getByLabel('Name').press('c')
  await expect(async () => {
    await page.clock.runFor(2_000)
    expect([statuses.filter((status) => status === 403).length, starts]).toEqual([2, 3])
  }).toPass({ timeout: 60_000, intervals: [100] })
  const masked = recording()
  await show('sixth-text')
  for (let i = 0; i < 12; i++) {
    await page.getByLabel('Name').press('End')
    await page.clock.runFor(10_000)
  }
  expect(starts).toBe(3)
  expect(recording().text).toBe(masked.text)
  expect(masked.text.slice(before.text.length)).not.toMatch(/(first|fifth|sixth)-text/)

  // The next page load is recorded without masking.
  await page.goto(`${server}/shop`)
  await live(page, () => recording().text.slice(masked.text.length).includes('first-text'))
  // One entry for the visit.
  await expect.poll(() => query(`select count(*) from replay_sessions join sites on id=site_id where public_id='${site}'`), { timeout: 15_000 }).toBe('1')
})

for (const [mode, project] of Object.entries(asking)) {
  test(`the first consent starts one recording, and a withdrawal ends it, ${mode}`, async ({ page }) => {
    test.setTimeout(120_000)
    if (!running) await start()
    const asked: string[] = []
    page.on('request', (request) => asked.push(new URL(request.url()).pathname))
    await page.addInitScript(() => Object.defineProperty(navigator, 'webdriver', { get: () => false }))
    await page.clock.install()
    await page.route(`${server}/shop`, (route) => route.fulfill({
      contentType: 'text/html',
      body: `<!doctype html><link rel="icon" href="data:,"><title>Shop</title><p id="text">early-text</p><input aria-label="Name"><script src="/js/${project}.js" data-site="${project}" data-consent="required" data-allow-localhost></script>`,
    }))
    const show = (text: string) => page.locator('#text').evaluate((node, value) => { node.textContent = value }, text)
    const consent = (granted: boolean) => page.evaluate((value) => (window as unknown as { supermetry: { consent(granted: boolean): void } }).supermetry.consent(value), granted)
    await page.goto(`${server}/shop`)
    await page.getByLabel('Name').press('a')
    await page.clock.runFor(30_000)
    await show('next-text')
    expect(asked.filter((path) => path !== '/shop' && path !== `/js/${project}.js`)).toEqual([])

    await consent(true)
    await live(page, () => recording(project).text.includes('next-text'))
    expect(recording(project).text).not.toContain('early-text')
    expect(asked.filter((path) => /\/(api\/replay\/start|s)$/.test(path))).toHaveLength(1)

    await consent(false)
    const ended = recording(project).text
    const known = asked.length
    await show('late-text')
    for (let i = 0; i < 12; i++) {
      await page.getByLabel('Name').press('End')
      await page.clock.runFor(10_000)
    }
    expect(asked.slice(known)).toEqual([])
    expect(recording(project).text).toBe(ended)
  })
}
