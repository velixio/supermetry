import type { Page } from '@playwright/test'

import { expect, test } from './fixtures'
import { account, enrollSecondFactor, expectAccessible, fromNewAddress, provider, screenshot, signInAtProvider, signInWithPassword, sql, useProvider } from './sso-helpers'

// Single sign-on next to passwords, against the real server and a small provider of our own.

const at = useProvider()
// bypassCSP: axe is an inline script. actionTimeout: a click on a page that is just leaving must not hang.
test.use({ bypassCSP: true, actionTimeout: 10_000 })
test.beforeEach(({ page }) => fromNewAddress(page))

const goOn = (page: Page) => page.getByRole('link', { name: `Continue with ${provider}` })
const signInThere = (page: Page) => page.getByRole('link', { name: 'Sign in at the provider' })
const reasons = ['rate_limited', 'setup', 'expired', 'no_account', 'exists', 'account', 'email', 'invitation', 'person', 'not_connected', 'not_fresh',
  'needs_password', 'connected', 'taken', 'unavailable', 'denied', 'clock', 'provider', 'server']

test('the sign-in page goes to the provider only after a click, and keeps where to go next', async ({ page, owner }) => {
  const person = account(owner, 'signin', { connected: true })
  at.person = { ...person.person, sub: 'someone-unknown' }
  await page.goto('/login?next=%2Fapp%2Faccount%2Fsessions')
  await expect(goOn(page)).toBeVisible()
  await expect(page.getByLabel('Password', { exact: true })).toBeVisible()
  await page.waitForTimeout(1_000)
  expect(at.visits).toBe(0)
  await expectAccessible(page)
  await screenshot(page, 'login-dark')

  // Nobody here belongs to this person.
  await goOn(page).click()
  await signInThere(page).click()
  await expect(page.getByRole('alert')).toContainText('is not connected to a Supermetry account')
  await expect(page.getByRole('alert')).toBeFocused()
  await expect(page).toHaveURL('/login')
  await expectAccessible(page)
  await screenshot(page, 'login-error-dark')

  await goOn(page).click()
  await page.getByRole('link', { name: 'Cancel at the provider' }).click()
  await expect(page.getByRole('alert')).toContainText('refused the sign-in, or you cancelled it')

  at.person = person.person
  await goOn(page).click()
  await signInThere(page).click()
  await page.waitForURL('/app/account/sessions')
  await expect(page.getByRole('heading', { level: 1 })).toBeVisible()

  // The next person in this tab is not offered the page of this one.
  expect(await page.evaluate(() => sessionStorage.getItem('supermetry-sso-next'))).toBeNull()
  await page.context().clearCookies()
  await page.goto('/login?sso_error=email')
  await expect(goOn(page)).toHaveAttribute('href', '/api/private/auth/oidc/start?next=%2Fapp')
})

test('a slow answer about the settings holds nothing back and moves nothing', async ({ page }) => {
  let arrive = () => {}
  const wait = new Promise<void>((resolve) => { arrive = resolve })
  await page.route('**/api/private/auth/config', async (route) => { await wait; await route.continue() })
  await page.goto('/login')
  const email = page.getByLabel('Email')
  await email.fill('typed@supermetry.test', { timeout: 4_000 })
  const place = await email.boundingBox()
  await expect(goOn(page)).toHaveCount(0)
  arrive()
  await expect(goOn(page)).toBeVisible()
  expect(await email.boundingBox()).toEqual(place)
  await expect(email).toBeFocused()
  await expect(email).toHaveValue('typed@supermetry.test')
  await expectAccessible(page)
})

test('a password sign-in never goes on to the provider', async ({ page, owner }) => {
  const person = account(owner, 'next')
  await page.goto(`/login?next=${encodeURIComponent('/api/private/auth/%6Fidc/start')}`)
  await page.getByLabel('Email').fill(person.email)
  await page.getByLabel('Password', { exact: true }).fill(owner.password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await page.waitForURL((url) => url.pathname.startsWith('/app'))
  expect(at.visits).toBe(0)
})

test('every reason has its own text, and the address loses it', async ({ page }) => {
  const seen = new Set<string>()
  for (const reason of [...reasons, 'something_new']) {
    await page.goto(`/login?sso_error=${reason}`)
    const alert = page.getByRole('alert')
    await expect(alert).toBeVisible()
    await expect(page).toHaveURL('/login')
    const text = await alert.innerText()
    expect(text).not.toContain(reason.includes('_') ? reason : `sso_error=${reason}`)
    seen.add(text)
  }
  // An unknown reason says the same as "server".
  expect(seen.size).toBe(reasons.length)
})

test('the second factor follows the provider, with a recovery code', async ({ page, owner }) => {
  const person = account(owner, 'code', { connected: true })
  await signInWithPassword(page, person.email, owner.password)
  const [recovery] = await enrollSecondFactor(page, owner.password)
  await page.context().clearCookies()
  await fromNewAddress(page)

  at.person = person.person
  await page.goto('/login?next=%2Fapp%2Faccount%2Fsecurity')
  await goOn(page).click()
  await signInThere(page).click()
  await expect(page.getByLabel('Authentication code')).toBeFocused()
  await expectAccessible(page)
  await page.getByLabel('Authentication code').fill('000000')
  await page.getByRole('button', { name: 'Verify' }).click()
  await expect(page.getByRole('alert')).toContainText('not correct')
  await page.getByRole('button', { name: 'Use a recovery code' }).click()
  await page.getByLabel('Recovery code').fill(recovery!)
  await page.getByRole('button', { name: 'Verify' }).click()
  await page.waitForURL('/app/account/security')
  await expect(page.getByText(`Your account is connected to ${provider}.`)).toBeVisible()
})

test('the code is asked for although someone else is signed in, and the page to go to survives', async ({ page, owner }) => {
  const person = account(owner, 'second', { connected: true })
  const someone = account(owner, 'signedin')
  await signInWithPassword(page, person.email, owner.password)
  const [recovery] = await enrollSecondFactor(page, owner.password)
  await page.context().clearCookies()
  await fromNewAddress(page)

  at.person = person.person
  const visit = async () => {
    await page.goto('/login?next=%2Fapp%2Faccount%2Fsecurity')
    await goOn(page).click()
    await expect(signInThere(page)).toBeVisible()
  }
  await visit()
  // The visit ends too late: the person starts again and still gets to the same page.
  await signInThere(page).click()
  await expect(page.getByLabel('Authentication code')).toBeVisible()
  await page.route('**/api/private/auth/oidc/code', (route) => route.fulfill({ status: 401, contentType: 'application/problem+json', body: '{"code":"sso_expired"}' }))
  await page.getByLabel('Authentication code').fill('000000')
  await page.getByRole('button', { name: 'Verify' }).click()
  await expect(goOn(page)).toHaveAttribute('href', '/api/private/auth/oidc/start?next=%2Fapp%2Faccount%2Fsecurity')
  await page.unroute('**/api/private/auth/oidc/code')

  await visit()
  await signInWithPassword(page, someone.email, owner.password)
  await signInThere(page).click()
  await expect(page.getByLabel('Authentication code')).toBeFocused()
  await page.waitForTimeout(500)
  await page.getByRole('button', { name: 'Use a recovery code' }).click()
  await page.getByLabel('Recovery code').fill(recovery!)
  await page.getByRole('button', { name: 'Verify' }).click()
  await page.waitForURL('/app/account/security')
  await expect(page.getByText(`Your account is connected to ${provider}.`)).toBeVisible()
})

test('an invitation is accepted through the provider, and only with the invited address', async ({ page, owner }) => {
  const email = `invited-${Date.now().toString(36)}@supermetry.test`
  const created = await page.request.post(`/api/private/orgs/${owner.orgId}/invitations`, { headers: { ...owner.apiHeaders, Origin: String(test.info().project.use.baseURL) }, data: { email, role: 'editor' } })
  expect(created.ok(), await created.text()).toBe(true)
  const link = new URL((await created.json() as { link: string }).link)
  await page.goto(link.pathname + link.search)
  await expect(page.getByText(`At ${provider}, use the account with the address ${email}.`)).toBeVisible()
  await expect(page.getByLabel('Password', { exact: true })).toBeVisible()
  await expectAccessible(page)
  await screenshot(page, 'invitation-dark')
  const invitation = page.url()
  // Whatever an earlier visit left behind in this tab goes away when the invitation starts.
  await page.evaluate(() => sessionStorage.setItem('supermetry-sso-next', '/app/someone-else'))

  at.person = { sub: `sub-${email}`, email: 'other@id.test', name: 'New Person' }
  await page.getByRole('button', { name: `Continue with ${provider}` }).click()
  await signInThere(page).click()
  await expect(page.getByRole('alert')).toContainText('This invitation is for another email address.')
  await expect(goOn(page)).toHaveAttribute('href', '/api/private/auth/oidc/start?next=%2Fapp')

  at.person.email = email
  await page.goto(invitation)
  await page.getByRole('button', { name: `Continue with ${provider}` }).click()
  await signInThere(page).click()
  await page.waitForURL((url) => url.pathname.startsWith('/app'))
  expect(sql(owner.schema, `select password_set from users where email='${email}'`)).toBe('f')
})

test('connect, see the address once, change the password, disconnect', async ({ page, owner }) => {
  const person = account(owner, 'connect')
  await signInWithPassword(page, person.email, owner.password)
  const requests: string[] = []
  page.on('request', (request) => requests.push(request.url()))
  at.person = person.person
  await page.goto('/app/account/security')
  const connect = page.getByRole('button', { name: `Connect to ${provider}` })
  await connect.click()
  await page.getByRole('dialog').getByLabel('Password').press('Escape')
  await expect(connect).toBeFocused()
  await connect.click()
  await page.getByRole('dialog').getByLabel('Password').fill(owner.password)
  await page.getByRole('dialog').getByRole('button', { name: 'Confirm' }).click()
  await signInThere(page).click()
  const shown = page.getByText(`Connected to ${person.person.email} at ${provider}.`)
  await expect(shown).toBeVisible()
  await expect(shown).toBeFocused()
  await expect(page).toHaveURL('/app/account/security')
  await expectAccessible(page)
  await screenshot(page, 'account-connected-light')
  // Not in an address and not in the browser's storage.
  expect(requests.join('\n')).not.toContain(encodeURIComponent(person.person.email))
  expect(await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, history.state]))).not.toContain(person.person.email)
  await page.reload()
  await expect(page.getByText(`Your account is connected to ${provider}.`)).toBeVisible()
  await expect(shown).toHaveCount(0)

  await page.goto('/app/account/profile')
  await page.locator('#current-password').fill(owner.password)
  await page.locator('#new-password').fill('another-password-1')
  await page.getByRole('button', { name: 'Change password' }).click()
  await expect(page.getByText(`Your account is still connected to ${provider}.`)).toBeVisible()
  await page.getByRole('link', { name: 'Check the connection' }).click()
  await page.getByRole('button', { name: `Disconnect from ${provider}` }).click()
  await expect(page.getByText(`Disconnected from ${provider}.`)).toBeVisible()
  await expect(page.getByRole('button', { name: `Connect to ${provider}` })).toBeVisible()
  expect(sql(owner.schema, `select count(*) from user_identities where user_id=${person.id}`)).toBe('0')
})

test('connecting explains an old sign-in at the provider', async ({ page, owner }) => {
  const person = account(owner, 'old')
  await signInWithPassword(page, person.email, owner.password)
  at.person = person.person
  at.signedInAgo = 3 * 3600
  await page.goto('/app/account/security')
  await page.getByRole('button', { name: `Connect to ${provider}` }).click()
  await page.getByRole('dialog').getByLabel('Password').fill(owner.password)
  await page.getByRole('dialog').getByRole('button', { name: 'Confirm' }).click()
  await signInThere(page).click()
  await expect(page.getByRole('alert')).toContainText('Your confirmation ran out while you were at Example ID')
  await expect(page).toHaveURL('/app/account/security')
  await expectAccessible(page)
})

test('without a password: confirm in a new tab, set a password, then disconnect', async ({ page, owner }) => {
  const person = account(owner, 'bare', { password: false, connected: true })
  await signInAtProvider(page, person.person, at)
  await expect(page.getByText('Your account has no password, so Example ID is your only way to sign in.')).toBeVisible()
  await expect(page.getByRole('button', { name: /^Disconnect/ })).toHaveCount(0)
  await expectAccessible(page)
  await page.getByRole('link', { name: 'Set a password' }).click()

  await page.locator('#new-password').fill('a-first-password-1')
  await page.getByRole('button', { name: 'Set password' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toContainText(`Sign in again at ${provider}`)
  await expectAccessible(page)
  const opened = page.waitForEvent('popup')
  await dialog.getByRole('button', { name: `Confirm at ${provider}` }).click()
  const tab = await opened
  await expect(signInThere(tab)).toBeVisible()
  await expect(dialog.getByRole('button', { name: 'Continue' })).toBeFocused()
  await dialog.getByRole('button', { name: 'Continue' }).click()
  await expect(dialog.getByRole('alert')).toContainText('You have not confirmed yet.')
  const size = page.viewportSize()!
  for (const width of [320, size.width]) {
    await page.setViewportSize({ width, height: size.height })
    expect(await dialog.evaluate((element) => {
      const box = element.getBoundingClientRect()
      return [...element.querySelectorAll('button')].map((button) => button.getBoundingClientRect()).filter((button) => button.left < box.left || button.right > box.right).length
    }), `buttons outside the dialog at ${width}px`).toBe(0)
  }
  await screenshot(page, 'confirm-light')

  await signInThere(tab).click()
  await expect(tab.getByRole('status').filter({ hasText: 'Confirmed.' })).toBeFocused()
  await expect(tab).toHaveURL('/sso/done')
  await expectAccessible(tab)
  await screenshot(tab, 'done-dark')
  await tab.close()
  await dialog.getByRole('button', { name: 'Continue' }).click()
  // What the person typed was still there.
  await expect(page.getByText('Password changed. Your other sessions were signed out.')).toBeVisible()
  expect(sql(owner.schema, `select password_set from users where id=${person.id}`)).toBe('t')

  await page.getByRole('link', { name: 'Check the connection' }).click()
  await page.getByRole('button', { name: `Disconnect from ${provider}` }).click()
  await expect(page.getByText(`Disconnected from ${provider}.`)).toBeVisible()
})

test('cancelling the confirmation keeps the form and changes nothing', async ({ page, owner }) => {
  const person = account(owner, 'cancel', { password: false, connected: true })
  await signInAtProvider(page, person.person, at, '/app/account/profile')
  await page.locator('#new-password').fill('a-first-password-1')
  await page.getByRole('button', { name: 'Set password' }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Cancel' }).click()
  await expect(page.getByRole('alert')).toContainText('You did not confirm, so nothing was changed.')
  await expect(page.locator('#new-password')).toHaveValue('a-first-password-1')
  await expect(page.getByRole('button', { name: 'Set password' })).toBeFocused()
})

test('a provider that does not say when people signed in: the way to a password', async ({ page, owner }) => {
  const person = account(owner, 'silent', { password: false, connected: true })
  at.signedInAgo = null
  await signInAtProvider(page, person.person, at)
  await page.getByRole('button', { name: 'Set up authenticator' }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Continue' }).click()
  const opened = page.waitForEvent('popup')
  await page.getByRole('button', { name: `Confirm at ${provider}` }).click()
  const tab = await opened
  await signInThere(tab).click()
  await expect(tab.getByRole('alert')).toContainText('Set a password and confirm with that.')
  await tab.getByRole('button', { name: 'Send reset link' }).click()
  await expect(tab.getByRole('status').filter({ hasText: person.email })).toBeVisible()
  await expectAccessible(tab)
})

test('administration: the reset link comes before disconnecting an account without a password', async ({ page, owner }) => {
  const admin = account(owner, 'admin', { admin: true })
  const bare = account(owner, 'target', { password: false, connected: true })
  await signInWithPassword(page, admin.email, owner.password)
  await page.goto(`/app/admin/users/${bare.id}`)
  await expect(page.getByText(`Connected to ${provider}`)).toBeVisible()
  await expectAccessible(page)
  await page.getByRole('button', { name: `Disconnect from ${provider}` }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Confirm' }).click()
  await page.getByRole('dialog').getByLabel('Password').press('Escape')
  await expect(page.getByRole('alertdialog').getByRole('button', { name: 'Confirm' })).toBeFocused()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Confirm' }).click()
  await page.getByRole('dialog').getByLabel('Password').fill(owner.password)
  await page.getByRole('dialog').getByRole('button', { name: 'Confirm' }).click()
  const alert = page.getByRole('alert')
  await expect(alert).toContainText('Send a password reset link first.')
  await expect(page.getByRole('button', { name: `Disconnect from ${provider}` })).toBeFocused()
  await screenshot(page, 'admin-light')
  await alert.getByRole('button').click()
  await expect(page.getByRole('dialog')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('button', { name: 'Send password reset' })).toBeFocused()

  sql(owner.schema, `update users set password_set=true where id=${bare.id}`)
  await page.getByRole('button', { name: `Disconnect from ${provider}` }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Confirm' }).click()
  await expect(page.getByText(`Not connected to ${provider}`)).toBeVisible()
  await expect(page.getByText(`Disconnected from ${provider}.`)).toBeFocused()
  await expect(page.getByRole('button', { name: `Disconnect from ${provider}` })).toHaveCount(0)
})

for (const way of ['sign-in', 'invitation'] as const) {
  test(`another tab does not keep the previous person after a provider ${way}`, async ({ page, owner }) => {
    const first = account(owner, `first-${way}`)
    const second = account(owner, `second-${way}`, { connected: true })
    if (way === 'sign-in') {
      at.person = second.person
      await page.goto('/login')
      await goOn(page).click()
    } else {
      const email = `tab-${Date.now().toString(36)}@supermetry.test`
      const created = await page.request.post(`/api/private/orgs/${owner.orgId}/invitations`, { headers: { ...owner.apiHeaders, Origin: String(test.info().project.use.baseURL) }, data: { email, role: 'viewer' } })
      const link = new URL((await created.json() as { link: string }).link)
      at.person = { sub: `sub-${email}`, email, name: 'Tab Person' }
      await page.goto(link.pathname + link.search)
      await page.getByRole('button', { name: `Continue with ${provider}` }).click()
    }
    await expect(signInThere(page)).toBeVisible()

    // Meanwhile somebody signs in with a password in a second tab.
    const other = await page.context().newPage()
    await signInWithPassword(other, first.email, owner.password)
    await other.goto('/app/account/profile')
    await expect(other.getByRole('textbox', { name: 'Display name' })).toHaveValue(`Person first-${way}`)

    await signInThere(page).click()
    await page.waitForURL((url) => url.pathname.startsWith('/app'))
    await expect(other).not.toHaveURL('/app/account/profile')
    await expect(other.getByText(`Person first-${way}`)).toHaveCount(0)
  })
}

test('another tab keeps its page and typed text when the same person signs in again', async ({ page, owner }) => {
  const same = account(owner, 'again', { connected: true })
  at.person = same.person
  await page.goto('/login')
  await goOn(page).click()
  await expect(signInThere(page)).toBeVisible()
  const other = await page.context().newPage()
  await signInWithPassword(other, same.email, owner.password)
  await other.goto('/app/account/profile')
  const name = other.getByRole('textbox', { name: 'Display name' })
  await name.fill('Typed before')

  // While the server takes its time to say who that is, the page is covered and cannot be used.
  let answer = () => {}
  const held = new Promise<void>((resolve) => { answer = resolve })
  await other.route('**/api/private/me', async (route) => { await held; await route.continue() })
  await signInThere(page).click()
  await page.waitForURL((url) => url.pathname.startsWith('/app'))
  await other.bringToFront()
  await expect(other.getByRole('status').filter({ hasText: 'Checking who is signed in' })).toBeVisible()
  await expect(other.locator('#root')).toHaveAttribute('inert', '')
  await expect(name).not.toBeFocused()
  // Nor does a page saved as PDF hold what is under the cover.
  await other.emulateMedia({ media: 'print' })
  await expect(name).toBeHidden()
  await other.emulateMedia({ media: null })
  await expect(name).toBeVisible()
  answer()
  await expect(other.locator('[data-slot=session-cover]')).toHaveCount(0)
  await expect(name).toBeFocused()
  await expect(other).toHaveURL('/app/account/profile')
  await expect(name).toHaveValue('Typed before')
  const saved = other.waitForResponse((response) => response.request().method() === 'PATCH')
  await other.getByRole('button', { name: 'Save name' }).click()
  expect((await saved).ok()).toBe(true)
})

test('a failed visit while signed in says why and who is signed in', async ({ page, owner }) => {
  const person = account(owner, 'stays', { connected: true })
  await signInWithPassword(page, person.email, owner.password)
  await page.goto('/login?sso_error=denied')
  const message = page.getByRole('alert')
  await expect(message).toContainText(`${provider} refused the sign-in, or you cancelled it.`)
  await expect(message).toContainText(person.email)
  await expect(message).toBeFocused()
  await expectAccessible(page)
  await page.getByRole('link', { name: 'Open Supermetry' }).click()
  await page.waitForURL((url) => url.pathname.startsWith('/app'))
})

test('narrow phones in every language, and right to left', async ({ page, owner }) => {
  test.setTimeout(240_000)
  const person = account(owner, 'narrow', { connected: true, admin: true })
  const other = account(owner, 'narrowuser', { connected: true })
  await page.setViewportSize({ width: 320, height: 640 })
  const problems: string[] = []
  const visit = async (code: string, path: string, ready: string) => {
    await page.goto(path)
    await expect(page.locator('html')).toHaveAttribute('lang', code)
    await expect(page.locator(ready).first()).toBeVisible()
    const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
    if (over > 0) problems.push(`${code} ${path}: ${over}px too wide`)
  }
  const locales = ['ar', 'bn', 'de', 'en', 'es', 'fr', 'hi', 'id', 'it', 'ja', 'ko', 'nl', 'pl', 'pt', 'ru', 'tr', 'zh']
  await page.goto('/login')
  const use = (code: string) => page.evaluate((value) => localStorage.setItem('supermetry.locale', value), code)
  for (const code of locales) {
    await use(code)
    await visit(code, '/login?sso_error=no_account', 'a[href*="oidc/start"]')
    if (code === 'ar') { await expectAccessible(page); await screenshot(page, 'login-error-ar-narrow-dark') }
    await visit(code, '/sso/done?sso=confirmed', '[role=status]')
  }
  await signInWithPassword(page, person.email, owner.password)
  for (const code of locales) {
    await use(code)
    await visit(code, `/app/admin/users/${other.id}`, '#user-memberships')
    await visit(code, '/login?sso_error=no_account', '[role=alert]')
    if (code === 'ar') await expectAccessible(page)
    await visit(code, '/app/account/security?sso_error=not_fresh', '[role=alert]')
    if (code === 'ar') { await expect(page.locator('html')).toHaveAttribute('dir', 'rtl'); await expectAccessible(page); await screenshot(page, 'account-ar-narrow-light') }
  }
  expect(problems).toEqual([])
  await use('en')
  await page.evaluate(() => localStorage.setItem('theme', 'dark'))
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto('/app/account/security')
  await expect(page.getByText(`Your account is connected to ${provider}.`)).toBeVisible()
  await expectAccessible(page)
  await screenshot(page, 'account-dark')
})
