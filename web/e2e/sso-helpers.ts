import { execFileSync } from 'node:child_process'
import { createHmac } from 'node:crypto'

import type { Page } from '@playwright/test'

import { blocking, describeViolations, runAxe } from './axe'
import { expect, test, type Owner } from './fixtures'
import { SSOProvider } from './sso-provider'

export const provider = 'Example ID'

/** Starts the provider for the tests of a file. */
export function useProvider(): SSOProvider {
  if (process.env.SUPERMETRY_E2E_SSO !== '1') throw new Error('these tests need SUPERMETRY_E2E_SSO=1')
  const server = `http://127.0.0.1:${process.env.SUPERMETRY_E2E_PORT}`
  const instance = new SSOProvider(Number(process.env.SUPERMETRY_E2E_SSO_PORT), `${server}/api/private/auth/oidc/callback`)
  test.beforeAll(() => instance.start())
  test.afterAll(() => instance.stop())
  test.beforeEach(() => { instance.signedInAgo = 0; instance.visits = 0 })
  return instance
}

export function sql(schema: string, statement: string): string {
  if (!/^supermetry_e2e_\d+$/.test(schema)) throw new Error('isolated e2e schema required')
  const dsn = new URL(process.env.SUPERMETRY_TEST_DSN!)
  dsn.searchParams.set('options', `-csearch_path=${schema}`)
  return execFileSync('psql', [dsn.toString(), '-qAt', '-v', 'ON_ERROR_STOP=1', '-c', statement], { stdio: ['ignore', 'pipe', 'pipe'] }).toString().trim()
}

let clients = 0
/** The server allows few attempts in a row from one address; each step comes from another one. */
export const fromNewAddress = (page: Page) => page.context().setExtraHTTPHeaders({ 'X-Forwarded-For': `198.51.100.${(clients += 1)}` })

export type Account = { id: string; email: string; person: SSOProvider['person'] }

/** A new account and a person at the provider, connected or not. */
export function account(owner: Pick<Owner, 'schema' | 'email' | 'orgId'>, name: string, options: { password?: boolean; connected?: boolean; admin?: boolean } = {}): Account {
  const unique = `${name}-${Date.now().toString(36)}`
  const email = `${unique}@supermetry.test`
  const person = { sub: `subject-${unique}`, email: `${unique}@id.test`, name: `Person ${name}` }
  const id = sql(owner.schema, `
    with account as (
      insert into users(email,name,password_hash,password_set,is_admin)
        select '${email}','Person ${name}',password_hash,${options.password !== false},${options.admin === true} from users where email='${owner.email}' returning id
    ), member as (insert into memberships(org_id,user_id,role) select ${owner.orgId},id,'owner' from account)
    select id from account`)
  if (options.connected) {
    sql(owner.schema, `insert into user_identities(user_id,issuer,subject) values (${id},'http://127.0.0.1:${process.env.SUPERMETRY_E2E_SSO_PORT}','${person.sub}')`)
  }
  return { id, email, person }
}

export async function signInWithPassword(page: Page, email: string, password: string) {
  const login = await page.request.post('/api/private/auth/login', { headers: { Origin: String(test.info().project.use.baseURL) }, data: { email, password, device_label: 'sso' } })
  expect(login.ok(), await login.text()).toBe(true)
}

/** Signs in through the provider, starting on our sign-in page. */
export async function signInAtProvider(page: Page, person: SSOProvider['person'], at: SSOProvider, next = '/app/account/security') {
  at.person = person
  await page.goto(`/login?next=${encodeURIComponent(next)}`)
  await page.getByRole('link', { name: `Continue with ${provider}` }).click()
  await page.getByRole('link', { name: 'Sign in at the provider' }).click()
  await page.waitForURL((url) => url.pathname === next)
}

/** Turns two-factor authentication on for an account that is signed in with its password; returns recovery codes. */
export async function enrollSecondFactor(page: Page, password: string): Promise<string[]> {
  const csrf = (await page.context().cookies()).find((cookie) => cookie.name === 'supermetry_csrf')!.value
  const headers = { Origin: String(test.info().project.use.baseURL), 'X-CSRF-Token': csrf }
  const enrolled = await page.request.post('/api/private/me/totp', { headers, data: { current_password: password } })
  expect(enrolled.ok(), await enrolled.text()).toBe(true)
  const { url, recovery_codes } = await enrolled.json() as { url: string; recovery_codes: string[] }
  const bits = [...new URL(url).searchParams.get('secret') ?? ''].map((c) => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0')).join('')
  const step = Buffer.alloc(8)
  step.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30_000)))
  const mac = createHmac('sha1', Buffer.from((bits.match(/.{8}/g) ?? []).map((byte) => parseInt(byte, 2)))).update(step).digest()
  const code = String((mac.readUInt32BE(mac[19]! & 15) & 0x7fffffff) % 1_000_000).padStart(6, '0')
  const confirmed = await page.request.patch('/api/private/me/totp', { headers, data: { code } })
  expect(confirmed.ok(), await confirmed.text()).toBe(true)
  return recovery_codes
}

/** Needs bypassCSP: axe is an inline script. */
export async function expectAccessible(page: Page) {
  const violations = blocking(await runAxe(page))
  expect(violations, describeViolations(violations)).toEqual([])
}

export const screenshot = (page: Page, name: string) => page.screenshot({ path: `e2e/screenshots/sso-${name}.png`, fullPage: true })
