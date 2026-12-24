import { execFileSync } from 'node:child_process'
import { createHmac } from 'node:crypto'

import type { Page } from '@playwright/test'

import { axeAvailable, axeMissing, blocking, describeViolations, runAxe } from './axe'
import { expect, test, type Owner } from './fixtures'

const createdAt = '2026-10-01T09:15:00.000Z'
const lastSeenAt = new Date(Date.now() - 24 * 60 * 60 * 1000).toISOString()
const legacyCreatedAt = '2026-09-01T00:00:00.000Z'
const legacyLastSeenAt = new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString()
const syntheticIP = '2001:db8:1234:5678:abcd:ef01:2345:6789'

function seedSessions(owner: Owner) {
  if (!/^supermetry_e2e_\d+$/.test(owner.schema)) throw new Error('isolated e2e schema required')
  const dsn = process.env.SUPERMETRY_TEST_DSN
  if (!dsn) throw new Error('SUPERMETRY_TEST_DSN is required')
  execFileSync('psql', [dsn, '-v', 'ON_ERROR_STOP=1', '-v', `schema=${owner.schema}`, '-v', `email=${owner.email}`], {
    input: `SET search_path TO :"schema";
      INSERT INTO user_sessions(id_hash,user_id,created_at,last_seen_at,expires_at,device_label,ip_address,country_code,browser)
      SELECT decode(repeat('ab',32),'hex'),id,'${createdAt}','${lastSeenAt}',now()+interval '1 day','Synthetic Firefox','${syntheticIP}','DE','Firefox'
      FROM users WHERE email=:'email';
      INSERT INTO user_sessions(id_hash,user_id,created_at,last_seen_at,expires_at,device_label)
      SELECT decode(repeat('cd',32),'hex'),id,'${legacyCreatedAt}','${legacyLastSeenAt}',now()+interval '1 day','Legacy session'
      FROM users WHERE email=:'email';`,
    stdio: ['pipe', 'pipe', 'pipe'],
  })
}

test('account sessions show real sign-in metadata, legacy fallbacks, local times and mobile revocation', async ({ page, owner }) => {
  await owner.login(page, '/app/account/sessions')
  const response = await page.request.get('/api/private/me/sessions')
  expect(response.ok()).toBe(true)
  const { data } = await response.json()
  const current = data.find((session: { Current: boolean }) => session.Current)
  expect(current).toMatchObject({ IPAddress: '127.0.0.1', CountryCode: '', Browser: 'Chrome' })
  expect(Number.isFinite(Date.parse(current.CreatedAt))).toBe(true)
  expect(Date.parse(current.LastSeenAt)).toBeGreaterThanOrEqual(Date.parse(current.CreatedAt))

  seedSessions(owner)
  await page.reload()
  await expect(page.getByRole('heading', { name: 'Active sessions', exact: true })).toBeVisible()
  const list = page.getByRole('list', { name: 'Active account sessions' })
  const currentRow = list.getByRole('listitem').filter({ has: page.getByText('Current session', { exact: true }) })
  await expect(list.getByRole('listitem').first()).toContainText('Current session')
  await expect(currentRow.getByText('127.0.0.1', { exact: true })).toBeVisible()
  await expect(currentRow.getByText('Chrome', { exact: true })).toBeVisible()
  await expect(currentRow.locator('img[src^="/icons/"]')).toHaveCount(1)
  await expect(currentRow.getByText('Unknown', { exact: true })).toHaveCount(1)

  const synthetic = list.getByRole('listitem').filter({ hasText: syntheticIP })
  await expect(synthetic.getByText('Germany (DE)', { exact: true })).toBeVisible()
  await expect(synthetic.locator('img[src^="/flags/"]')).toHaveCount(1)
  for (const instant of [createdAt, lastSeenAt]) {
    const time = synthetic.locator(`time[datetime="${instant}"]`)
    await expect(time).toBeVisible()
    await expect(time).toHaveAttribute('title', new RegExp(instant.replaceAll('.', '\\.')))
    const local = await page.evaluate(value => new Date(value).toLocaleString(undefined, {
      year: 'numeric', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit', second: '2-digit', timeZoneName: 'short',
    }), instant)
    await expect(time).toHaveText(local)
    await expect(time).toHaveAttribute('aria-label', `${local} (${instant})`)
  }
  const legacy = list.getByRole('listitem').filter({ has: page.locator(`time[datetime="${legacyCreatedAt}"]`) })
  await expect(legacy).toHaveCount(1)
  await expect(legacy.getByText('Unknown browser', { exact: true })).toBeVisible()
  await expect(legacy.getByText('Unknown', { exact: true })).toHaveCount(2)
  await expect(legacy.locator('time')).toHaveCount(2)

  await page.setViewportSize({ width: 375, height: 812 })
  await expect(synthetic.getByRole('button', { name: `Revoke Firefox session at ${syntheticIP}` })).toBeVisible()
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  const revoked = page.waitForResponse(response => response.request().method() === 'DELETE' && response.url().includes('/api/private/me/sessions/'))
  await synthetic.getByRole('button', { name: `Revoke Firefox session at ${syntheticIP}` }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Revoke session', exact: true }).click()
  expect((await revoked).ok()).toBe(true)
  await expect(synthetic).toHaveCount(0)
  await expect(currentRow).toHaveCount(1)
  const after = await page.request.get('/api/private/me/sessions')
  expect(after.ok()).toBe(true)
  expect((await after.json()).data.find((session: { ID: string }) => session.ID === current.ID)?.Current).toBe(true)
  expect((await page.request.get('/api/private/me')).ok()).toBe(true)

  const bulkButton = page.getByRole('button', { name: 'Sign out others' })
  await expect(bulkButton).toBeEnabled()
  await bulkButton.click()
  await expect(page.getByRole('heading', { name: 'Sign out all other devices?' })).toBeVisible()
  await expect(page.getByText(/^This signs out \d+ other login sessions? on your account\. This session stays signed in\.$/)).toBeVisible()
  await page.getByRole('button', { name: 'Cancel' }).click()
  await expect(legacy).toHaveCount(1)

  await bulkButton.click()
  const bulkRevoked = page.waitForResponse(response => response.request().method() === 'DELETE' && new URL(response.url()).pathname === '/api/private/me/sessions')
  await page.getByRole('button', { name: 'Sign out other sessions' }).click()
  expect((await bulkRevoked).ok()).toBe(true)
  await expect(legacy).toHaveCount(0)
  await expect(currentRow).toHaveCount(1)
  await expect(bulkButton).toBeDisabled()
  expect((await page.request.get('/api/private/me')).ok()).toBe(true)

  const currentRevoked = page.waitForResponse(response => response.request().method() === 'DELETE' && response.url().includes('/api/private/me/sessions/'))
  await currentRow.getByRole('button', { name: 'Revoke current session', exact: true }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Revoke session', exact: true }).click()
  expect((await currentRevoked).ok()).toBe(true)
  await expect(page).toHaveURL(url => url.pathname === '/login')
  await expect(page.getByRole('heading', { name: 'Sign in to Supermetry', exact: true })).toBeVisible()
  expect((await page.request.get('/api/private/me')).status()).toBe(401)
  await expect(page.getByRole('list', { name: 'Active account sessions' })).toHaveCount(0)
})

/** The authenticator code (RFC 6238) of the time step `offset` steps from now. */
function authenticatorCode(url: string, offset = 0): string {
  const secret = new URL(url).searchParams.get('secret') ?? ''
  const bits = [...secret].map(c => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0')).join('')
  const key = Buffer.from((bits.match(/.{8}/g) ?? []).map(byte => parseInt(byte, 2)))
  const step = Buffer.alloc(8)
  step.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30_000) + offset))
  const mac = createHmac('sha1', key).update(step).digest()
  return String((mac.readUInt32BE(mac[19] & 15) & 0x7fffffff) % 1_000_000).padStart(6, '0')
}

async function expectNoAxeViolations(page: Page) {
  if (!axeAvailable) throw new Error(axeMissing)
  const violations = blocking(await runAxe(page))
  expect(violations, describeViolations(violations)).toEqual([])
}

test('setting up two-factor shows the QR code and the key', async ({ page, owner }, testInfo) => {
  await owner.login(page, '/app/account/security')
  await page.getByRole('button', { name: 'Set up authenticator' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('Current password', { exact: true }).fill(owner.password)
  await dialog.getByRole('button', { name: 'Continue' }).click()
  const code = page.getByRole('img', { name: 'Authenticator setup QR code' })
  await expect(code).toBeVisible()
  await expect(page.getByLabel('Code from your authenticator app')).toBeVisible()
  await code.screenshot({ path: testInfo.outputPath('two-factor-qr.png') })

  // The recovery codes are shown only once, so they have to be readable on a phone too.
  const codes = page.getByRole('region', { name: 'Recovery codes' }).getByRole('listitem')
  await expect(codes).toHaveCount(10)
  for (const width of [320, 768, 1280]) {
    await page.setViewportSize({ width, height: 800 })
    // The sidebar needs a moment to fold away after the change.
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth), { message: `page at ${width} px` }).toBeLessThanOrEqual(width)
    const boxes = await codes.evaluateAll((items) => items.map((item) => {
      const { left, right, top, bottom } = item.getBoundingClientRect()
      return { left, right, top, bottom, cut: item.scrollWidth > item.clientWidth }
    }))
    expect(boxes.filter((box) => box.cut), `cut codes at ${width} px`).toEqual([])
    const overlaps = boxes.some((a, i) => boxes.some((b, j) => i < j && a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom))
    expect(overlaps, `overlapping codes at ${width} px`).toBe(false)
    await page.screenshot({ path: testInfo.outputPath(`recovery-codes-${width}.png`), fullPage: true })
  }
})

/** The new codes are shown only once, in a dialog that is higher than a small phone. Returns one of them. */
async function newRecoveryCodesOnASmallPhone(page: Page, password: string, code: string): Promise<string> {
  await page.setViewportSize({ width: 320, height: 568 })
  await page.goto('/app/account/security')
  await page.getByRole('button', { name: 'Regenerate recovery codes' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('Current password', { exact: true }).fill(password)
  await dialog.getByRole('button', { name: /recovery code/i }).click()
  await dialog.getByLabel('Recovery code').fill(code)
  await dialog.getByRole('button', { name: 'Regenerate codes' }).click()
  const codes = dialog.getByRole('listitem')
  await expect(codes).toHaveCount(10)
  const fresh = (await codes.first().textContent())!
  const done = dialog.getByRole('button', { name: 'Done' })
  for (const part of [dialog.getByRole('heading', { name: 'Regenerate recovery codes' }), codes.last(), dialog.getByRole('button', { name: 'Download codes' }), done]) {
    await part.scrollIntoViewIfNeeded()
    await expect(part).toBeInViewport({ ratio: 1 })
  }
  await done.click()
  await expect(dialog).toHaveCount(0)
  return fresh
}

test('an account with two-factor signs in with an app code and with a recovery code', async ({ browser, owner, request }) => {
  const headers = owner.apiHeaders
  const enrolled = await request.post('/api/private/me/totp', { headers, data: { current_password: owner.password } })
  expect(enrolled.ok(), await enrolled.text()).toBe(true)
  const { url, recovery_codes: recovery } = await enrolled.json() as { url: string; recovery_codes: string[] }
  let unused = recovery[1]
  const confirmed = await request.patch('/api/private/me/totp', { headers, data: { code: authenticatorCode(url) } })
  expect(confirmed.ok(), await confirmed.text()).toBe(true)
  try {
    // A code works once, so the sign-in uses the next one.
    for (const useRecovery of [false, true]) {
      const context = await browser.newContext({ bypassCSP: true }) // axe is an inline script
      const page = await context.newPage()
      await page.goto('/login')
      await page.getByLabel('Email').fill(owner.email)
      await page.getByLabel('Password', { exact: true }).fill(owner.password)
      await page.getByRole('button', { name: 'Sign in', exact: true }).click()
      const app = page.getByLabel('Authentication code')
      await expect(app).toBeFocused()
      await expect(app).toHaveAccessibleDescription('Six-digit code from your authenticator app. Each code works once.')
      await expectNoAxeViolations(page)
      if (useRecovery) {
        // Only spaces: an error in the page and no request.
        await app.fill('   ')
        await page.getByRole('button', { name: 'Verify', exact: true }).click()
        await expect(page.getByRole('alert')).toHaveText('Enter the six-digit code from your authenticator app.')
        await expect(app).toBeFocused()
        await expectNoAxeViolations(page)
        await page.keyboard.press('Tab')
        await page.keyboard.press('Enter')
        const field = page.getByLabel('Recovery code')
        await expect(field).toBeFocused()
        await expect(page.getByRole('alert')).toHaveCount(0)
        await expectNoAxeViolations(page)
        await field.fill(recovery[0])
      } else {
        const code = authenticatorCode(url, 1)
        await app.fill(`${code.slice(0, 3)} ${code.slice(3)}`)
      }
      const signIn = page.waitForRequest(sent => new URL(sent.url()).pathname === '/api/private/auth/login')
      await page.getByRole('button', { name: 'Verify', exact: true }).click()
      expect(Object.keys((await signIn).postDataJSON()).sort()).toEqual(['email', 'password', 'totp_code'])
      await expect(page).not.toHaveURL(address => address.pathname === '/login')
      expect((await page.request.get('/api/private/me')).ok()).toBe(true)
      if (useRecovery) unused = await newRecoveryCodesOnASmallPhone(page, owner.password, unused)
      await context.close()
    }
  } finally {
    const disabled = await request.delete('/api/private/me/totp', { headers, data: { current_password: owner.password, code: unused } })
    expect(disabled.ok(), await disabled.text()).toBe(true)
  }
})
