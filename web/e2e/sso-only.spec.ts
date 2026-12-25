import type { Page } from '@playwright/test'

import { expect, test, type Owner } from './fixtures'
import { account, expectAccessible, fromNewAddress, provider, screenshot, signInAtProvider, sql, useProvider } from './sso-helpers'

// Password sign-in turned off (SUPERMETRY_PASSWORD_SIGNIN=false). Until an administrator is connected, administrators
// can still use a password; the fixtures sign in that way, so each test takes its own connection away again.

const at = useProvider()
// bypassCSP: axe is an inline script. actionTimeout: a click on a page that is just leaving must not hang.
test.use({ bypassCSP: true, actionTimeout: 10_000 })
test.beforeEach(({ page }) => fromNewAddress(page))

const goOn = (page: Page) => page.getByRole('link', { name: `Continue with ${provider}` })

/** Connects an administrator, which turns passwords off for everybody. */
async function withConnectedAdmin(owner: Owner, run: (admin: ReturnType<typeof account>) => Promise<void>) {
  const admin = account(owner, 'only', { admin: true, connected: true })
  try {
    await run(admin)
  } finally {
    sql(owner.schema, `delete from user_identities where user_id=${admin.id}`)
  }
}

test('until an administrator is connected, administrators can use a password', async ({ page, owner }) => {
  await page.goto('/login')
  await expect(goOn(page)).toBeVisible()
  await expect(page.getByText('Only administrators can sign in with a password here')).toBeVisible()
  await expect(page.getByLabel('Password', { exact: true })).toHaveCount(0)
  await expectAccessible(page)
  await screenshot(page, 'only-administrators-dark')
  await page.getByRole('button', { name: 'Sign in as an administrator' }).press('Enter')
  await expect(page.getByLabel('Email')).toBeFocused()

  // Someone else is told why it does not work.
  const member = account(owner, 'member')
  await page.getByLabel('Email').fill(member.email)
  await page.getByLabel('Password', { exact: true }).fill(owner.password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(page.getByRole('alert')).toContainText('You cannot sign in to this server with a password.')

  await page.getByLabel('Email').fill(owner.email)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await page.waitForURL((url) => url.pathname.startsWith('/app'))
})

test('with a connected administrator there is no password form', async ({ page, owner }) => {
  await withConnectedAdmin(owner, async (admin) => {
    await page.goto('/login?sso_error=exists')
    await expect(goOn(page)).toBeVisible()
    await expect(page.locator('input')).toHaveCount(0)
    await expect(page.getByRole('link', { name: /Forgot password|Create an account/ })).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Sign in as an administrator' })).toHaveCount(0)
    // Not "sign in with your password".
    await expect(page.getByRole('alert')).toContainText('Ask an administrator of this server for help.')
    await expectAccessible(page)
    await screenshot(page, 'only-dark')

    await page.goto('/login?notice=reset')
    await expect(page.getByText('Your password is saved. It confirms important actions.')).toBeVisible()

    await signInAtProvider(page, admin.person, at)
    await expect(page.getByText(`You cannot disconnect, because people sign in to this server only with ${provider}.`)).toBeVisible()
    await expect(page.getByRole('button', { name: /^Disconnect/ })).toHaveCount(0)
    await page.goto('/app/admin/users')
    await expect(page.getByText(`People sign in only with ${provider}`)).toBeVisible()
    await expect(page.getByRole('button', { name: 'Add user' })).toHaveCount(0)
    await expectAccessible(page)
  })
})

test('a person who could not sign in again is not told to sign out', async ({ page, owner }) => {
  await withConnectedAdmin(owner, async () => {
    // As after a change of provider: no password, and no connection to this one.
    const person = account(owner, 'stranded', { password: false, connected: true })
    await signInAtProvider(page, person.person, at)
    sql(owner.schema, `delete from user_identities where user_id=${person.id}`)
    await page.goto('/app/account/security')
    await page.getByRole('button', { name: `Connect to ${provider}` }).click()
    await expect(page.getByRole('dialog')).toContainText('Do not sign out')
    await expect(page.getByRole('dialog')).not.toContainText('Forgot password?')
    await expectAccessible(page)

    await page.context().clearCookies()
    await page.goto('/login?sso_error=no_account')
    await expect(page.getByRole('alert')).toContainText('Ask an administrator of this server for an invitation')
  })
})

/** The path of a new invitation, and the address it is for. */
async function invite(page: Page, owner: Owner, name: string) {
  const email = `${name}-${Date.now().toString(36)}@supermetry.test`
  const created = await page.request.post(`/api/private/orgs/${owner.orgId}/invitations`, { headers: { ...owner.apiHeaders, Origin: String(test.info().project.use.baseURL) }, data: { email, role: 'viewer' } })
  expect(created.ok(), await created.text()).toBe(true)
  const link = new URL((await created.json() as { link: string }).link)
  return { email, path: link.pathname + link.search }
}

test('an invitation offers only the provider', async ({ page, owner }) => {
  const { email, path } = await invite(page, owner, 'only-invited')
  await page.goto(path)
  await expect(page.getByRole('button', { name: `Continue with ${provider}` })).toBeVisible()
  await expect(page.locator('input')).toHaveCount(0)
  await expectAccessible(page)
  at.person = { sub: `sub-${email}`, email, name: 'Only Person' }
  await page.getByRole('button', { name: `Continue with ${provider}` }).click()
  await page.getByRole('link', { name: 'Sign in at the provider' }).click()
  await page.waitForURL((url) => url.pathname.startsWith('/app'))
})

test('an invitation whose settings come late keeps its form in place and says what works', async ({ page, owner }) => {
  await withConnectedAdmin(owner, async () => {
    const { path } = await invite(page, owner, 'late-settings')
    let arrive = () => {}
    const wait = new Promise<void>((resolve) => { arrive = resolve })
    await page.route('**/api/private/auth/config', async (route) => { await wait; await route.continue() })
    await page.goto(path)
    const name = page.getByLabel('Name')
    await name.fill('Late Person', { timeout: 4_000 })
    const refused = page.getByRole('alert').filter({ hasText: 'You cannot sign in to this server with a password. Continue with SSO.' })
    await page.getByLabel('Password', { exact: true }).fill(owner.password)
    await page.getByRole('button', { name: 'Accept invitation' }).click()
    await expect(refused).toBeVisible()

    await name.focus()
    const place = await name.boundingBox()
    arrive()
    const goOn = page.getByRole('button', { name: `Continue with ${provider}` })
    await expect(goOn).toBeVisible()
    expect(await name.boundingBox()).toEqual(place)
    await expect(name).toBeFocused()
    await expect(name).toHaveValue('Late Person')
    await expect(page.getByText(`You cannot sign in to this server with a password. Continue with ${provider}.`)).toBeVisible()
    await expect(page.getByText('or', { exact: true })).toHaveCount(0)
    await expectAccessible(page)
    await screenshot(page, 'only-invitation-late')
  })
})

test('an invitation that is slower than the settings never shows a password form', async ({ page, owner }) => {
  await withConnectedAdmin(owner, async () => {
    const { path } = await invite(page, owner, 'slow-invited')
    const later = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))
    await page.route('**/api/private/auth/config', async (route) => { await later(1_300); await route.continue() })
    await page.route('**/api/private/invitations/*', async (route) => { await later(1_900); await route.continue() })
    // Noticed also when it is there for a moment only.
    await page.addInitScript(() => {
      new MutationObserver(() => { if (document.querySelector('input')) document.documentElement.dataset.sawInput = 'yes' }).observe(document, { childList: true, subtree: true })
    })
    await page.goto(path)
    await expect(page.getByRole('button', { name: `Continue with ${provider}` })).toBeVisible()
    await expect(page.locator('input')).toHaveCount(0)
    expect(await page.evaluate(() => document.documentElement.dataset.sawInput)).toBeUndefined()
  })
})
