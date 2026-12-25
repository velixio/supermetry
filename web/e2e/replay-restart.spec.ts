import { spawn, execFileSync, type ChildProcess } from 'node:child_process'
import { once } from 'node:events'
import { mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { gunzipSync } from 'node:zlib'

import { expect, test, type Page } from '@playwright/test'

// A page is recorded while its server stops and starts again. The test has a server, a schema and a
// folder of its own, because the other tests need theirs to go on.
const port = Number(process.env.SUPERMETRY_E2E_PORT) + 40
const server = `http://127.0.0.1:${port}`
const schema = `supermetry_e2e_restart_${port}`
const dsn = process.env.SUPERMETRY_TEST_DSN!
const site = 'restart00001'
const secret = 'text-of-the-page'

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

const binary = (variable: string) => process.env[variable] ?? '../bin/supermetry'

async function start(program = binary('SUPERMETRY_E2E_RESTART_AFTER')) {
  running = spawn(program, ['serve'], { env: environment(), stdio: 'ignore' })
  await expect.poll(async () => (await fetch(`${server}/readyz`).catch(() => undefined))?.ok, { timeout: 60_000 }).toBe(true)
}

async function stop(signal: 'SIGTERM' | 'SIGKILL') {
  const ended = once(running!, 'exit')
  running!.kill(signal)
  await ended
}

type Recorded = { type: number }

/** The parts of the only recording file, in the order in which they were stored. */
function recording(): { text: string; events: Recorded[] } {
  const files = readdirSync(path.join(folder, 'replay'), { recursive: true, encoding: 'utf8' }).filter((name) => /\/\d+\.gz$/.test(name))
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

const snapshots = () => recording().events.filter((event) => event.type === 2).length

test.beforeAll(() => {
  folder = mkdtempSync(path.join(tmpdir(), 'supermetry-restart-'))
  psql('-f', 'e2e/drop-schema.sql', '-c', `create schema ${schema}`)
  execFileSync(binary('SUPERMETRY_E2E_RESTART_BEFORE'), ['migrate'], { env: environment(), stdio: 'ignore' })
  query(`with org as (insert into orgs(name,slug) values ('Restart','restart') returning id)
insert into sites(org_id,public_id,name,timezone,retention_class,allowed_hosts,settings)
select id,'${site}','Restart','UTC',30,array['127.0.0.1'],'{"replay":{"enabled":true,"mask":true,"sample_rate":100}}' from org`)
})

test.afterAll(async () => {
  if (running && running.exitCode === null && running.signalCode === null) await stop('SIGKILL')
  psql('-f', 'e2e/drop-schema.sql')
  if (folder) rmSync(folder, { recursive: true })
})

test('a page that stays open is recorded further after its server was stopped and after it was killed', async ({ page }) => {
  test.setTimeout(240_000)
  await start(binary('SUPERMETRY_E2E_RESTART_BEFORE'))
  let replaced = 0
  if (process.env.SUPERMETRY_E2E_RECORDER) {
    await page.route(/\/(replay|r)\.js\?/, (route) => { replaced++; return route.fulfill({ path: process.env.SUPERMETRY_E2E_RECORDER, contentType: 'application/javascript', headers: { 'Access-Control-Allow-Origin': '*' } }) })
  }
  const statuses: number[] = []
  page.on('response', (response) => { if (/\/(api\/replay\/chunk|c)$/.test(new URL(response.url()).pathname)) statuses.push(response.status()) })
  await page.addInitScript(() => Object.defineProperty(navigator, 'webdriver', { get: () => false }))
  await page.clock.install()
  await page.route(`${server}/shop`, (route) => route.fulfill({
    contentType: 'text/html',
    body: `<!doctype html><title>Shop</title><p id="text">${secret}</p><input aria-label="Name"><script src="/js/${site}.js" data-site="${site}" data-allow-localhost></script>`,
  }))
  await page.goto(`${server}/shop`)
  await live(page, () => snapshots() === 1)
  expect(replaced).toBe(process.env.SUPERMETRY_E2E_RECORDER ? 1 : 0)

  const firstStop = Date.now()
  let lastStart = 0
  for (const signal of ['SIGTERM', 'SIGKILL'] as const) {
    const before = recording()
    const known = snapshots()
    await stop(signal)
    await page.locator('#text').evaluate((node, text) => { node.textContent = text }, `${secret} while ${signal}`)
    await page.clock.runFor(15_000) // a part fails
    lastStart = Date.now()
    await start()
    await page.getByLabel('Name').press('a') // someone is there
    if (process.env.SUPERMETRY_E2E_RECORDER_KEEPS !== '1') await live(page, () => snapshots() > known)
    await page.locator('#text').evaluate((node, text) => { node.textContent = text }, `${secret} after ${signal}`)
    await live(page, () => recording().events.length > before.events.length)
    const after = recording()
    expect(after.text.startsWith(before.text)).toBe(true)
    const added = after.events.slice(before.events.length)
    console.log(`RESTART ${signal}: parts ${statuses.join(' ')}; added types ${added.map((event) => event.type).join(' ')}`)
    // What follows can be played: it begins with the page itself.
    if (process.env.SUPERMETRY_E2E_RECORDER_KEEPS !== '1') expect(added.slice(0, 2).map((event) => event.type)).toEqual([4, 2])
    expect(after.text).not.toContain(secret)
  }

  // One entry for the whole visit, from before the first stop until after the last start.
  // A server before 0.2.0 begins a second one; the hourly job of a later server merges them.
  const entries = process.env.SUPERMETRY_E2E_RESTART_AFTER ? 2 : 1
  await expect.poll(() => query(`select count(*)||' '||count(distinct session_id)||' '||count(distinct blob_key)||' '||(min(started_at)<to_timestamp(${firstStop / 1000}))||' '||(max(last_seen_at)>to_timestamp(${lastStart / 1000})) from replay_sessions`), { timeout: 15_000 }).toBe(`${entries} 1 1 true true`)
  expect(query('select bytes from replay_sessions')).toMatch(/^[1-9]/)
})
