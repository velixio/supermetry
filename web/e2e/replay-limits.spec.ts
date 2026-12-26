import { spawn, execFileSync, type ChildProcess } from 'node:child_process'
import { once } from 'node:events'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'

import { expect, test } from '@playwright/test'

// The limits of the instance come from its environment, so the test starts a server of its own with and
// without them.
const port = Number(process.env.SUPERMETRY_E2E_PORT) + 46
const server = `http://127.0.0.1:${port}`
const schema = `supermetry_e2e_limits_${port}`
const dsn = process.env.SUPERMETRY_TEST_DSN!
const account = { email: 'owner@supermetry.test', password: 'supermetry-e2e-password' }
const chosen = { enabled: true, mask: true, sample_rate: 80, retention_days: 90, quota_bytes: 3 * 1024 ** 3 }
const limits = {
  SUPERMETRY_REPLAY_MASK: 'true',
  SUPERMETRY_REPLAY_SAMPLE_RATE: '20',
  SUPERMETRY_REPLAY_RETENTION_DAYS: '30',
  SUPERMETRY_REPLAY_QUOTA: '1GB',
}

let folder = ''
let running: ChildProcess | undefined

const psql = (...args: string[]) => execFileSync('psql', [dsn, '-qAt', '-v', 'ON_ERROR_STOP=1', '-v', `schema=${schema}`, ...args], { encoding: 'utf8' }).trim()

function environment(extra: Record<string, string> = {}) {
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
    SUPERMETRY_PASSWORD_SIGNIN: 'true',
    SUPERMETRY_SITES_FILE: '',
    ...extra,
  }
}

const supermetry = (...args: string[]) => execFileSync('../bin/supermetry', args, { env: environment(), encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] })

async function stop() {
  if (!running || running.exitCode !== null || running.signalCode !== null) return
  const ended = once(running, 'exit')
  running.kill('SIGKILL')
  await ended
}

async function start(extra?: Record<string, string>) {
  await stop()
  running = spawn('../bin/supermetry', ['serve'], { env: environment(extra), stdio: 'ignore' })
  await expect.poll(async () => (await fetch(`${server}/readyz`).catch(() => undefined))?.ok, { timeout: 60_000 }).toBe(true)
}

test.beforeAll(() => {
  folder = mkdtempSync(path.join(tmpdir(), 'supermetry-limits-'))
  psql('-f', 'e2e/drop-schema.sql', '-c', `create schema ${schema}`)
  supermetry('migrate')
})

test.afterAll(async () => {
  await stop()
  psql('-f', 'e2e/drop-schema.sql')
  if (folder) rmSync(folder, { recursive: true })
})

test('what a project has chosen survives a save under the limits of the instance', async ({ page }) => {
  test.setTimeout(180_000)
  const reset = supermetry('user', 'create', '--email', account.email, '--org', 'Acme').trim()
  await start()
  const headers = { Origin: server }
  const confirmed = await page.request.post(`${server}/api/private/auth/password-reset/confirm`, { headers, data: { token: new URL(reset).pathname.split('/').pop(), password: account.password } })
  expect(confirmed.ok(), await confirmed.text()).toBe(true)
  const login = await page.request.post(`${server}/api/private/auth/login`, { headers, data: { ...account, device_label: 'Limits' } })
  expect(login.ok(), await login.text()).toBe(true)
  const csrf = (await page.context().cookies(server)).find((cookie) => cookie.name === 'supermetry_csrf')!.value
  const org = JSON.parse(await (await page.request.get(`${server}/api/private/orgs`)).text()).data[0]
  const signed = { ...headers, 'X-CSRF-Token': csrf, 'X-Supermetry-Org': String(org.org_id ?? org.OrgID) }
  const created = await page.request.post(`${server}/api/private/sites`, { headers: signed, data: { name: 'Shop', hosts: ['shop.test'], timezone: 'UTC', retention_days: 30, revenue_currency: 'USD' } })
  expect(created.ok(), await created.text()).toBe(true)
  const site = await created.json()
  const settings = `${server}/api/private/sites/${site.id ?? site.ID}/replay-settings`
  const saved = await page.request.put(settings, { headers: signed, data: chosen })
  expect(saved.ok(), await saved.text()).toBe(true)

  await start(limits)
  await page.goto(`${server}/app/${org.org_slug ?? org.OrgSlug}/${site.slug ?? site.Slug}/settings/replay`)
  await expect(page.getByLabel('Sample rate (%)')).toHaveValue('20')
  await expect(page.getByText('Configured: 80. Effective: 20.')).toBeVisible()
  await expect(page.getByText('Configured masking: on. Effective masking: on.')).toBeVisible()
  await page.getByLabel('Consent', { exact: true }).selectOption('always')
  await page.getByRole('button', { name: 'Save replay settings' }).click()
  await expect(page.getByText('Replay settings saved')).toBeVisible()
  await expect(page.getByText('Configured: 80. Effective: 20.')).toBeVisible()

  await start()
  const after = await (await page.request.get(settings)).json()
  expect({
    enabled: after.enabled, mask: after.mask.value, sample_rate: after.sample_rate.value,
    retention_days: after.retention_days.value, quota_bytes: after.quota_bytes.value, consent: after.consent,
  }).toEqual({ ...chosen, consent: 'always' })
})
