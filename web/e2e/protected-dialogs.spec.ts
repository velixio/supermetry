import { execFileSync } from 'node:child_process'
import { createHmac } from 'node:crypto'

import type { Page, Request, Route } from '@playwright/test'

import { expect, test, type Owner } from './fixtures'

// The server answers 401 to a wrong password or code and to an ended session. A mocked request
// cannot show the difference, so these tests talk to the real server.

const wrongPassword = 'not-the-password'
const refused = /password or the (verification |authentication )?code is wrong|password or (verification |authentication )?code is not correct|email address or the password is wrong|current password is wrong/i

function sql(owner: Owner, statement: string): string {
  if (!/^supermetry_e2e_\d+$/.test(owner.schema)) throw new Error('isolated e2e schema required')
  const dsn = new URL(process.env.SUPERMETRY_TEST_DSN!)
  dsn.searchParams.set('options', `-csearch_path=${owner.schema}`)
  return execFileSync('psql', [dsn.toString(), '-qAt', '-v', 'ON_ERROR_STOP=1', '-c', statement], { stdio: ['ignore', 'pipe', 'pipe'] }).toString().trim()
}

function authenticatorCode(url: string): string {
  const secret = new URL(url).searchParams.get('secret') ?? ''
  const bits = [...secret].map(c => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0')).join('')
  const key = Buffer.from((bits.match(/.{8}/g) ?? []).map(byte => parseInt(byte, 2)))
  const step = Buffer.alloc(8)
  step.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30_000)))
  const mac = createHmac('sha1', key).update(step).digest()
  return String((mac.readUInt32BE(mac[19] & 15) & 0x7fffffff) % 1_000_000).padStart(6, '0')
}

let clients = 0
/** The server allows few attempts in a row from one address; each step comes from another one. */
const fromNewAddress = (page: Page) => page.setExtraHTTPHeaders({ 'X-Forwarded-For': `198.51.100.${(clients += 1)}` })

type Account = { id: string; email: string; password: string; recovery: string[] }

/** An own account for each test: failed codes lock an account after a few attempts. */
async function signedInAdmin(page: Page, owner: Owner, name: string, secondFactor: boolean): Promise<Account> {
  const email = `dialog-${name}-${Date.now().toString(36)}@supermetry.test` // new for a repeated test
  const id = sql(owner, `
    with account as (
      insert into users(email,name,password_hash,is_admin)
        select '${email}','Dialog ${name}',password_hash,true from users where email='${owner.email}' returning id
    ), member as (insert into memberships(org_id,user_id,role) select ${owner.orgId},id,'owner' from account)
    select id from account`)
  const origin = String(test.info().project.use.baseURL)
  const login = await page.request.post('/api/private/auth/login', { headers: { Origin: origin }, data: { email, password: owner.password, device_label: name } })
  expect(login.ok(), await login.text()).toBe(true)
  const account: Account = { id, email, password: owner.password, recovery: [] }
  if (secondFactor) {
    const csrf = (await page.context().cookies()).find((cookie) => cookie.name === 'supermetry_csrf')!.value
    const headers = { Origin: origin, 'X-CSRF-Token': csrf }
    const enrolled = await page.request.post('/api/private/me/totp', { headers, data: { current_password: owner.password } })
    expect(enrolled.ok(), await enrolled.text()).toBe(true)
    const { url, recovery_codes } = await enrolled.json() as { url: string; recovery_codes: string[] }
    const confirmed = await page.request.patch('/api/private/me/totp', { headers, data: { code: authenticatorCode(url) } })
    expect(confirmed.ok(), await confirmed.text()).toBe(true)
    account.recovery = recovery_codes
  }
  return account
}

const endSessions = (owner: Owner, account: Account) => sql(owner, `delete from user_sessions where user_id=${account.id}`)

function countRequests(page: Page, matches: (request: Request) => boolean) {
  const seen: string[] = []
  page.on('request', (request) => { if (matches(request)) seen.push(request.url()) })
  return seen
}
const isSessionQuestion = (request: Request) => request.method() === 'GET' && new URL(request.url()).pathname === '/api/private/me'

/** Submits with a session that ended, looks at the page before the sign-in page replaces it, and signs in again. */
async function expectReturnAfterExpiry(page: Page, owner: Owner, account: Account, submit: () => Promise<void>) {
  const before = new URL(page.url())
  // The sign-in page takes a moment, and the old page writes down what it shows until its very end.
  await page.route((url) => url.pathname === '/login', async (route) => {
    await new Promise((resolve) => setTimeout(resolve, 1_000))
    await route.continue()
  })
  await page.evaluate(() => {
    window.addEventListener('pagehide', () => {
      sessionStorage.setItem('last-view', JSON.stringify({
        text: document.body.innerText, title: document.title, forms: document.querySelectorAll('input,[role=dialog],[role=alertdialog]').length,
      }))
    })
  })
  const leaving = page.waitForRequest((request) => new URL(request.url()).pathname === '/login')
  endSessions(owner, account)
  await submit()
  const next = new URL((await leaving).url()).searchParams.get('next')
  expect(next).toBe(before.pathname + before.search)
  await expect(page.getByRole('heading', { name: 'Sign in to Supermetry' })).toBeVisible()
  const last = JSON.parse(await page.evaluate(() => sessionStorage.getItem('last-view') ?? 'null')) as { text: string; title: string; forms: number }
  // Only the notice that the session is closing was left: no form, and nothing of the account.
  expect(last.text).toContain('Closing this session.')
  expect(last.forms).toBe(0)
  for (const secret of [account.email, owner.email, 'dialog-', 'Site 1', 'Acme']) expect(last.text + last.title).not.toContain(secret)

  await fromNewAddress(page)
  await page.getByLabel('Email').fill(account.email)
  await page.getByLabel('Password', { exact: true }).fill(account.password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  if (account.recovery.length) {
    await page.getByRole('button', { name: /recovery code/i }).click()
    await page.getByLabel('Recovery code').fill(account.recovery[0])
    await page.getByRole('button', { name: 'Verify', exact: true }).click()
  }
  await page.waitForURL((url) => url.pathname === before.pathname && url.search === before.search)
}

type Form = {
  name: string
  path: (owner: Owner) => string
  /** Prepares the server or the page, before it opens. */
  prepare?: (page: Page, owner: Owner, account: Account) => Promise<void> | void
  open: (page: Page, owner: Owner) => Promise<void>
  password: string
  submit: string
  /** Fills what the form needs besides the credentials. */
  fill?: (page: Page) => Promise<void>
  /** Sends the form when that takes more than its submit button. */
  confirm?: (page: Page) => Promise<void>
  secondFactor?: false
  /** The code field appears after the server asked for it. */
  asksForCode?: true
  inPage?: true
}

const target = 'dialog-target@supermetry.test'
const seedTarget = (owner: Owner) => sql(owner, `insert into users(email,name,password_hash) select '${target}','Dialog Target',password_hash from users where email='${owner.email}' on conflict do nothing`)
const updateStatus = {
  current_version: '1.2.0', latest_version: '1.3.0', update_available: true, release_url: null, published_at: null,
  checked_at: null, check_error: null, update_supported: true, deployment_mode: 'binary', job: null, history: [],
}

/**
 * Two forms need a service that the test server lacks, and it refuses them before it looks at the password. They get
 * the answer the server has for a wrong password; the session and its end are real.
 */
const refuseWhileSignedIn = (page: Page, owner: Owner, account: Account, url: string, code: string, detail: string) => page.route(url, (route) =>
  sql(owner, `select count(*) from user_sessions where user_id=${account.id}`) === '0'
    ? route.continue()
    : route.fulfill({ status: 401, contentType: 'application/problem+json', body: JSON.stringify({ type: 'about:blank', title: 'Unauthorized', status: 401, code, detail }) }))

const forms: Form[] = [
  {
    name: 'new recovery codes', path: () => '/app/account/security',
    open: (page) => page.getByRole('button', { name: 'Regenerate recovery codes' }).click(),
    password: 'Current password', submit: 'Regenerate codes',
  },
  {
    name: 'two-factor off', path: () => '/app/account/security',
    open: (page) => page.getByRole('button', { name: 'Disable authenticator' }).click(),
    password: 'Current password', submit: 'Disable 2FA',
  },
  {
    name: 'sign in as user', path: () => '/app/admin/users', prepare: (_, owner) => { seedTarget(owner) },
    open: (page) => page.getByRole('button', { name: `Sign in as user: ${target}` }).click(),
    password: 'Your password', submit: 'Sign in as user',
  },
  {
    name: 'admin password reset', path: (owner) => { seedTarget(owner); return `/app/admin/users/${sql(owner, `select id from users where email='${target}'`)}` },
    open: (page) => page.getByRole('button', { name: 'Send password reset' }).click(),
    password: 'Your password', submit: 'Confirm',
  },
  {
    name: 'organization deletion', path: (owner) => `/app/${owner.orgSlug}/settings`,
    open: (page) => page.getByRole('button', { name: 'Delete organization' }).click(),
    password: 'Current password', submit: 'Confirm deletion',
  },
  {
    name: 'data purge', path: (owner) => `/app/${owner.orgSlug}/${owner.siteSlug}/settings/tracking`,
    open: async () => {}, inPage: true,
    fill: async (page) => {
      await page.getByLabel('From', { exact: true }).fill('2020-01-01')
      await page.getByLabel('To', { exact: true }).fill('2020-01-02')
      await page.getByLabel('Source', { exact: true }).fill('spam-site.example')
    },
    password: 'Your password', submit: 'Delete matching traffic',
  },
  {
    // The test server has no updater.
    name: 'update', path: () => '/app/admin/update',
    prepare: async (page, owner, account) => {
      await page.route('**/api/private/admin/update', (route) => route.fulfill({ json: updateStatus }))
      await refuseWhileSignedIn(page, owner, account, '**/api/private/admin/update/apply', 'wrong_password_or_code', 'password or verification code is invalid')
    },
    open: (page) => page.getByRole('button', { name: 'Update to 1.3.0' }).click(),
    password: 'Current password', submit: 'Start update',
  },
  {
    name: 'account deletion', path: () => '/app/account/profile', open: async () => {}, inPage: true,
    password: 'Delete account password', submit: 'Delete account',
    confirm: async (page) => {
      await page.getByRole('button', { name: 'Delete account', exact: true }).click()
      await page.getByRole('button', { name: 'Permanently delete account' }).click()
    },
  },
  {
    name: 'email change', path: () => '/app/account/profile', open: async () => {}, inPage: true, secondFactor: false,
    // The test server sends no email.
    prepare: (page, owner, account) => refuseWhileSignedIn(page, owner, account, '**/api/private/me/email', 'wrong_password_or_email', 'password or email address is invalid'),
    fill: (page) => page.getByLabel('New email').fill('dialog-new@supermetry.test'),
    password: 'Email change password', submit: 'Send confirmation',
  },
  {
    name: 'password change', path: () => '/app/account/profile', open: async () => {}, inPage: true, secondFactor: false,
    fill: (page) => page.getByLabel('New password', { exact: true }).fill('another-password-123'),
    password: 'Current password', submit: 'Change password',
  },
  {
    name: 'API key roll', path: (owner) => `/app/${owner.orgSlug}/settings/api-keys`,
    prepare: async (page, owner, account) => {
      const csrf = (await page.context().cookies()).find((cookie) => cookie.name === 'supermetry_csrf')!.value
      const created = await page.request.post(`/api/private/orgs/${owner.orgId}/api-keys`, {
        headers: { Origin: String(test.info().project.use.baseURL), 'X-CSRF-Token': csrf, 'X-Supermetry-Org': String(owner.orgId) },
        data: { name: `dialog-key-${account.id}`, scopes: ['stats:read'] },
      })
      expect(created.ok(), await created.text()).toBe(true)
      // Older than the ten minutes in which the server does not ask again.
      sql(owner, `update user_sessions set created_at=now()-interval '1 hour', reauth_at=null where user_id=${account.id}`)
    },
    open: async (page) => {
      await page.getByRole('row', { name: /dialog-key-/ }).last().getByRole('button').last().click()
      await page.getByRole('menuitem', { name: 'Roll key' }).click()
      await page.getByRole('dialog').getByRole('button', { name: 'Roll key' }).click()
      await expect(page.getByRole('dialog', { name: 'Confirm it is you' })).toBeVisible()
    },
    password: 'Password', submit: 'Confirm', asksForCode: true,
  },
]

for (const form of forms) {
  test(`${form.name}: a wrong password or code is an error in the form, an ended session is not`, async ({ page, owner }) => {
    test.setTimeout(60_000)
    const account = await signedInAdmin(page, owner, form.name.replaceAll(' ', '-').toLowerCase(), form.secondFactor !== false)
    await form.prepare?.(page, owner, account)
    const path = form.path(owner)
    await page.goto(path)
    await form.open(page, owner)
    const scope = form.inPage ? page.locator('main') : page.getByRole('dialog').last()
    const password = scope.getByLabel(form.password, { exact: true })
    const code = scope.getByLabel('Authentication code', { exact: true })
    const submit = () => form.confirm ? form.confirm(page) : scope.getByRole('button', { name: form.submit, exact: true }).click()
    const questions = countRequests(page, isSessionQuestion)
    const error = page.getByText(refused)

    await test.step('wrong password', async () => {
      await fromNewAddress(page)
      await form.fill?.(page)
      await password.fill(wrongPassword)
      if (form.secondFactor !== false && await code.count()) await code.fill('000000')
      await submit()
      await expect(error).toBeVisible()
      await expect(password).toHaveValue(wrongPassword)
      await expect(page).toHaveURL((url) => url.pathname === path)
    })

    if (form.secondFactor !== false) {
      await test.step('wrong code', async () => {
        await fromNewAddress(page)
        if (form.confirm) await page.getByRole('button', { name: 'Cancel' }).click()
        await password.fill(owner.password)
        if (form.asksForCode) {
          await submit()
          await expect(code).toBeFocused()
          await expect(error).toHaveCount(0)
        }
        const asked = questions.length
        await code.fill('000000')
        const answer = page.waitForResponse((response) => response.status() === 401 && !['GET'].includes(response.request().method()))
        await submit()
        await answer
        await expect(error).toBeVisible()
        await expect(password).toHaveValue(owner.password)
        await expect(page).toHaveURL((url) => url.pathname === path)
        expect(questions.length - asked).toBe(1)
      })
    }

    await test.step('ended session', async () => {
      await fromNewAddress(page)
      if (form.confirm) await page.getByRole('button', { name: 'Cancel' }).click()
      await expectReturnAfterExpiry(page, owner, account, submit)
    })
  })
}

const isQuery = (url: URL) => /^\/api\/private\/(query|revenue|sites\/\d+\/cohorts\/evaluate)/.test(url.pathname)

test('several refusals at once ask for the session once and do not loop', async ({ page, owner }) => {
  await signedInAdmin(page, owner, 'burst', false)
  const waiting: Route[] = []
  let asked = 0
  let counting = false
  await page.route((url) => isQuery(url), async (route) => {
    if (route.request().method() !== 'POST') return route.continue()
    waiting.push(route)
  })
  await page.route('**/api/private/me', async (route) => {
    if (!counting) return route.continue()
    asked++
    await new Promise((resolve) => setTimeout(resolve, 500))
    await route.continue()
  })
  const path = `/app/${owner.orgSlug}/${owner.siteSlug}`
  await page.goto(path)
  await expect.poll(() => waiting.length).toBeGreaterThan(3)
  counting = true
  const documents = countRequests(page, (request) => request.isNavigationRequest())
  const refuse = (route: Route) => route.fulfill({ status: 401, contentType: 'application/problem+json', body: '{"status":401,"title":"Unauthorized"}' })
  await Promise.all(waiting.splice(0).map(refuse))
  await page.waitForTimeout(1_500)
  expect(asked).toBe(1)
  expect(documents).toEqual([])
  expect(new URL(page.url()).pathname.replace(/\/$/, '')).toBe(path)
})

test('several requests after the session ended leave the page once', async ({ page, owner }) => {
  const account = await signedInAdmin(page, owner, 'ended-burst', false)
  await page.goto(`/app/${owner.orgSlug}/${owner.siteSlug}`)
  await expect(page.getByRole('button', { name: /^Visitors [\d,.]+/ })).toBeVisible()
  // The requests wait here until the session has ended, so that they are refused together.
  const waiting: Route[] = []
  await page.route((url) => /^\/api\/private\/(query|stats\/)/.test(url.pathname), (route) => { waiting.push(route) })
  await page.keyboard.press('c')
  await expect.poll(() => waiting.length).toBeGreaterThan(2)
  const documents = countRequests(page, (request) => request.isNavigationRequest())
  const questions = countRequests(page, isSessionQuestion)
  endSessions(owner, account)
  // Collected before the page sees the first one, because that one closes the page.
  const answers = await Promise.all(waiting.map(async (route) => ({ route, response: await route.fetch() })))
  expect(answers.map(({ response }) => response.status())).toEqual(answers.map(() => 401))
  await Promise.all(answers.map(({ route, response }) => route.fulfill({ response }).catch(() => undefined)))
  await page.waitForURL((url) => url.pathname === '/login')
  await expect(page.getByRole('heading', { name: 'Sign in to Supermetry' })).toBeVisible()
  await page.waitForTimeout(1_000)
  expect(documents).toHaveLength(1)
  // One question by the old page at most, one by the sign-in page.
  expect(questions.length).toBeLessThanOrEqual(2)
})

test('a background save that is refused says so, and leaves the page if the session ended', async ({ page, owner }) => {
  const account = await signedInAdmin(page, owner, 'background', false)
  await page.route('**/api/private/me', (route) => route.request().method() === 'PATCH' && route.request().postData()?.includes('"table"')
    ? route.fulfill({ status: 401, contentType: 'application/problem+json', body: '{"status":401,"title":"Unauthorized","detail":"valid authentication is required"}' })
    : route.continue())
  const path = `/app/${owner.orgSlug}/sites`
  await page.goto(path)
  await page.getByRole('radio', { name: /table/i }).click()
  await expect(page.locator('[data-sonner-toast]')).toHaveText(/valid authentication is required/)
  await expect(page).toHaveURL((url) => url.pathname === path)
  await expectReturnAfterExpiry(page, owner, account, () => page.getByRole('radio', { name: /card/i }).click())
})

test('Cancel in the security dialog gives the focus back to the button that opened it', async ({ page, owner }) => {
  await signedInAdmin(page, owner, 'focus', true)
  await page.goto('/app/account/security')
  for (const name of ['Regenerate recovery codes', 'Disable authenticator']) {
    const button = page.getByRole('button', { name })
    await button.click()
    await page.getByRole('dialog').getByRole('button', { name: 'Cancel' }).click()
    await expect(button).toBeFocused()
    await button.click()
    await page.keyboard.press('Escape')
    await expect(button).toBeFocused()
  }
})
