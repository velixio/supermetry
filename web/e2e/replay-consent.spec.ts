import { spawn, execFileSync, type ChildProcess } from 'node:child_process'
import { once } from 'node:events'
import { mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { gunzipSync } from 'node:zlib'

import { expect, test, type Page } from '@playwright/test'

// A project is recorded until consent is set to never. The test has a server, a schema and a folder of its
// own, because it stops the server.
const port = Number(process.env.SUPERMETRY_E2E_PORT) + 42
const server = `http://127.0.0.1:${port}`
const schema = `supermetry_e2e_consent_${port}`
const dsn = process.env.SUPERMETRY_TEST_DSN!
const site = 'consent00001'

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

async function stop(signal: 'SIGTERM' | 'SIGKILL') {
  const ended = once(running!, 'exit')
  running!.kill(signal)
  await ended
}

/** Everything that is stored of recordings, as text. */
function stored(): string {
  const files = readdirSync(path.join(folder, 'replay'), { recursive: true, encoding: 'utf8' }).filter((name) => name.endsWith('.gz')).sort()
  return files.map((name) => gunzipSync(readFileSync(path.join(folder, 'replay', name))).toString()).join('')
}

/** Lets the page live until the condition is met. The recorder sends every ten seconds. */
async function live(page: Page, condition: () => boolean) {
  await expect(async () => {
    await page.clock.runFor(2_000)
    expect(condition()).toBe(true)
  }).toPass({ timeout: 30_000, intervals: [100] })
}

test.beforeAll(() => {
  folder = mkdtempSync(path.join(tmpdir(), 'supermetry-consent-'))
  psql('-f', 'e2e/drop-schema.sql', '-c', `create schema ${schema}`)
  execFileSync('../bin/supermetry', ['migrate'], { env: environment(), stdio: 'ignore' })
  query(`with org as (insert into orgs(name,slug) values ('Consent','consent') returning id)
insert into sites(org_id,public_id,name,timezone,retention_class,allowed_hosts,settings)
select id,'${site}','Consent','UTC',30,array['127.0.0.1'],'{"replay":{"enabled":true,"sample_rate":100}}' from org`)
})

test.afterAll(async () => {
  if (running && running.exitCode === null && running.signalCode === null) await stop('SIGKILL')
  psql('-f', 'e2e/drop-schema.sql')
  if (folder) rmSync(folder, { recursive: true })
})

test('nothing is recorded any more when consent is set to never', async ({ context }) => {
  test.setTimeout(180_000)
  await start()
  const script = `${server}/js/${site}.js`
  const before = await (await fetch(script)).text()

  const open = async (body?: string) => {
    const page = await context.newPage()
    const requests: string[] = []
    const scripts: string[] = []
    page.on('request', (request) => {
      const { pathname, search } = new URL(request.url())
      requests.push(pathname)
      if (pathname.startsWith('/js/')) scripts.push(pathname + search)
    })
    await page.addInitScript(() => Object.defineProperty(navigator, 'webdriver', { get: () => false }))
    await page.clock.install()
    if (body) await page.route(script, (route) => route.fulfill({ contentType: 'application/javascript', body }))
    await page.route(`${server}/shop`, (route) => route.fulfill({
      contentType: 'text/html',
      body: `<!doctype html><title>Shop</title><p id="text">Shop</p><input aria-label="Name"><script src="/js/${site}.js" data-site="${site}" data-allow-localhost></script>`,
    }))
    await page.goto(`${server}/shop`)
    return { page, scripts, asked: (what: RegExp) => requests.filter((pathname) => what.test(pathname)).length }
  }
  const show = (page: Page, text: string) => page.locator('#text').evaluate((node, value) => { node.textContent = value }, text)
  const stay = async (page: Page, text: string) => {
    await show(page, text)
    for (let i = 0; i < 8; i++) {
      await page.getByLabel('Name').press('End')
      await page.clock.runFor(10_000)
    }
  }
  const recorder = /\/(replay|r)\.js$/
  const begins = /\/(api\/replay\/start|s)$/
  const parts = /\/(api\/replay\/chunk|c)$/

  const visitor = await open()
  await live(visitor.page, () => stored().includes('Shop'))
  await show(visitor.page, 'shown-before')
  await live(visitor.page, () => stored().includes('shown-before'))

  query(`update sites set settings=jsonb_set(settings,'{replay,consent}','"never"')`)
  // The server reads the projects again every 30 seconds.
  await expect.poll(async () => (await fetch(script)).text(), { timeout: 45_000, intervals: [500] }).toContain('d.replay="";')
  const known = stored()

  // The page that is open sends what it has, but nothing of it is stored.
  const sent = visitor.asked(parts)
  await stay(visitor.page, 'shown-after')
  expect(visitor.asked(parts)).toBeGreaterThan(sent)
  expect(stored()).toBe(known)

  for (const restarted of [false, true]) {
    if (restarted) {
      await stop('SIGTERM')
      await start()
    }
    // A page that loads now does not even fetch the recorder.
    const next = await open()
    await stay(next.page, 'shown-on-a-new-page')
    // The second script measures Web Vitals only.
    expect(next.scripts).toEqual([`/js/${site}.js`, `/js/${site}.js?m=v`])
    expect([next.asked(recorder), next.asked(begins), next.asked(parts)]).toEqual([0, 0, 0])
    // One that still has the script from before asks, and gets no.
    const old = await open(before)
    await stay(old.page, 'shown-with-the-old-script')
    expect([old.asked(recorder), old.asked(begins), old.asked(parts)]).toEqual([1, 1, 0])
    expect(stored()).toBe(known)
  }
  expect(query('select count(*) from replay_sessions')).toBe('1')

  // With the old choice again it records, so nothing else has kept it from recording.
  query(`update sites set settings=jsonb_set(settings,'{replay,consent}','"auto"')`)
  await expect.poll(async () => (await fetch(script)).text(), { timeout: 45_000, intervals: [500] }).not.toContain('d.replay="";')
  const again = await open()
  await show(again.page, 'shown-once-more')
  await live(again.page, () => stored().includes('shown-once-more'))
  expect(stored()).not.toMatch(/shown-(after|on-a-new-page|with-the-old-script)/)
})
