import { spawn, execFileSync, type ChildProcess } from 'node:child_process'
import { once } from 'node:events'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'

import { expect, test, type BrowserContext } from '@playwright/test'

// When a page is recorded: the setting of the project, the attributes of the script tag and the calls of the
// page together. The projects are made for this test, so it has a server and a schema of its own.
const port = Number(process.env.SUPERMETRY_E2E_PORT) + 44
const server = `http://127.0.0.1:${port}`
const schema = `supermetry_e2e_choice_${port}`
const dsn = process.env.SUPERMETRY_TEST_DSN!
const projects = {
  automatic: ['choice000001', '{"enabled":true,"sample_rate":100}'],
  always: ['choice000002', '{"enabled":true,"sample_rate":100,"consent":"always"}'],
  nobody: ['choice000003', '{"enabled":true,"sample_rate":0}'],
} as const

let folder = ''
let running: ChildProcess | undefined

const psql = (...args: string[]) => execFileSync('psql', [dsn, '-qAt', '-v', 'ON_ERROR_STOP=1', '-v', `schema=${schema}`, ...args], { encoding: 'utf8' }).trim()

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

test.beforeAll(async () => {
  test.setTimeout(120_000)
  folder = mkdtempSync(path.join(tmpdir(), 'supermetry-choice-'))
  psql('-f', 'e2e/drop-schema.sql', '-c', `create schema ${schema}`)
  execFileSync('../bin/supermetry', ['migrate'], { env: environment(), stdio: 'ignore' })
  const rows = Object.values(projects).map(([id, replay]) => `('${id}','{"replay":${replay}}'::jsonb)`)
  psql('-c', `set search_path=${schema}`, '-c', `with org as (insert into orgs(name,slug) values ('Choice','choice') returning id)
insert into sites(org_id,public_id,name,timezone,retention_class,allowed_hosts,settings)
select org.id,project.id,project.id,'UTC',30,array['127.0.0.1'],project.settings from org, (values ${rows.join(',')}) project(id,settings)`)
  running = spawn('../bin/supermetry', ['serve'], { env: environment(), stdio: 'ignore' })
  await expect.poll(async () => (await fetch(`${server}/readyz`).catch(() => undefined))?.ok, { timeout: 60_000 }).toBe(true)
})

test.afterAll(async () => {
  if (running && running.exitCode === null && running.signalCode === null) {
    const ended = once(running, 'exit')
    running.kill('SIGKILL')
    await ended
  }
  psql('-f', 'e2e/drop-schema.sql')
  if (folder) rmSync(folder, { recursive: true })
})

type Call = 'optIn()' | 'optOut()' | 'consent(true)' | 'consent(false)'

/** Opens a page of the project with these attributes on the script tag. */
async function open(context: BrowserContext, project: keyof typeof projects, attributes = '') {
  const page = await context.newPage()
  const starts: { consent: boolean; mode: string }[] = []
  let recorders = 0
  page.on('request', (request) => { if (/\/(replay|r)\.js$/.test(new URL(request.url()).pathname)) recorders += 1 })
  page.on('response', async (response) => {
    if (!/\/(api\/replay\/start|s)$/.test(new URL(response.url()).pathname)) return
    starts.push({ consent: response.request().postDataJSON().c, mode: (await response.json()).m })
  })
  await page.addInitScript(() => Object.defineProperty(navigator, 'webdriver', { get: () => false }))
  await page.route(`${server}/shop`, (route) => route.fulfill({
    contentType: 'text/html',
    body: `<!doctype html><title>Shop</title><p>Shop</p><script src="/js/${projects[project][0]}.js" data-allow-localhost ${attributes}></script>`,
  }))
  await page.goto(`${server}/shop`)
  await page.waitForFunction(() => 'consent' in (window as unknown as { supermetry: object }).supermetry)
  return {
    call: (...calls: Call[]) => page.evaluate(calls.map((name) => `supermetry.${name}`).join(';')),
    /** The page is recorded, and this is what its recorder said about consent. */
    recorded: async (consents: boolean[]) => {
      await expect.poll(() => starts).toEqual(consents.map((consent) => ({ consent, mode: 'full' })))
    },
    /** No further recording is asked for, and before the first one not even the recorder. */
    quiet: async (before = 0) => {
      await page.waitForTimeout(700)
      expect(starts.length).toBe(before)
      if (before === 0) expect(recorders).toBe(0)
    },
  }
}

test('optIn lifts an opt-out and is no consent', async ({ context }) => {
  const page = await open(context, 'always')
  await page.quiet()
  await page.call('optIn()')
  await page.quiet()
  await page.call('optOut()', 'optIn()')
  await page.quiet()
  await page.call('consent(true)')
  await page.recorded([true])

  // The consent from before the opt-out does not come back with optIn.
  await page.call('optOut()', 'optIn()')
  await page.quiet(1)
  await page.call('consent(true)')
  await page.recorded([true, true])
})

test('consent given after the opt-out counts once the visitor opts in', async ({ context }) => {
  const page = await open(context, 'always')
  await page.call('optOut()', 'consent(true)')
  await page.quiet()
  await page.call('optIn()')
  await page.recorded([true])
})

test('without a consent to wait for, optIn records again, but not after a no', async ({ context }) => {
  const page = await open(context, 'automatic')
  await page.recorded([false])
  await page.call('optOut()')
  await page.quiet(1)
  await page.call('optIn()')
  await page.recorded([false, false])
  await page.call('consent(false)', 'optOut()', 'optIn()')
  await page.quiet(2)
})

test('a page that waits for consent is not recorded after optIn', async ({ context }) => {
  const page = await open(context, 'automatic', 'data-consent="required"')
  await page.call('optIn()')
  await page.quiet()
  await page.call('optOut()', 'optIn()')
  await page.quiet()
})

for (const project of ['automatic', 'always'] as const) {
  test(`data-replay="never" on the page keeps it from being recorded: ${project}`, async ({ context }) => {
    const page = await open(context, project, 'data-replay="never"')
    await page.quiet()
    await page.call('optIn()', 'consent(true)')
    await page.quiet()
  })
}

test('a page can ask for consent, but not go without it', async ({ context }) => {
  const stricter = await open(context, 'automatic', 'data-replay="always"')
  await stricter.quiet()
  await stricter.call('consent(true)')
  await stricter.recorded([true])
  const looser = await open(context, 'always', 'data-replay="auto"')
  await looser.quiet()
  await looser.call('consent(true)')
  await looser.recorded([true])
})

test('with a sample rate of 0 the recorder is not even loaded', async ({ context }) => {
  const page = await open(context, 'nobody')
  await page.quiet()
  await page.call('optIn()', 'consent(true)')
  await page.quiet()
  // A recorder from before the change asks, and gets no.
  const answer = await fetch(`${server}/api/replay/start?r=2`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Origin: server, 'User-Agent': 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36' },
    body: JSON.stringify({ s: projects.nobody[0], u: `${server}/shop`, c: true }),
  })
  expect((await answer.json()).m).toBe('off')
})
