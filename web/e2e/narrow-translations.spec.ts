import type { Page } from '@playwright/test'

import { axePath } from './axe'
import { expect, test } from './fixtures'

const locales = ['en', 'ar', 'bn', 'de', 'es', 'fr', 'hi', 'id', 'it', 'ja', 'ko', 'nl', 'pl', 'pt', 'ru', 'tr', 'zh']

/** The elements that make the page wider than the window, by their text. */
const tooWide = (page: Page) => page.evaluate(() => {
  const room = document.documentElement.clientWidth
  if (document.documentElement.scrollWidth <= room) return []
  const scrolls = (element: Element | null): boolean => element !== null && element !== document.body
    && (getComputedStyle(element).overflowX !== 'visible' || scrolls(element.parentElement))
  return [...document.querySelectorAll('body *')]
    .filter((element) => { const box = element.getBoundingClientRect(); return box.width > 0 && (box.right > room + 1 || box.left < -1) && !scrolls(element.parentElement) })
    .map((element) => `${element.tagName} ${element.textContent?.trim().slice(0, 60)}`)
})

/** Buttons whose accessible name lacks their visible text (WCAG 2.5.3). */
async function misnamed(page: Page): Promise<string[]> {
  await page.addScriptTag({ path: axePath })
  return page.evaluate(async () => {
    const axe = (window as unknown as { axe: { run(context: unknown, options: unknown): Promise<{ violations: { nodes: { html: string }[] }[] }> } }).axe
    const { violations } = await axe.run(document, { runOnly: { type: 'rule', values: ['label-content-name-mismatch'] }, rules: { 'label-content-name-mismatch': { enabled: true } } })
    return violations.flatMap((violation) => violation.nodes.map((node) => node.html.slice(0, 200)))
  })
}

test.use({ bypassCSP: true, viewport: { width: 320, height: 640 } }) // axe is an inline script

async function inEveryLanguage(page: Page, path: string, ready: string, check: () => Promise<string[]>) {
  const problems: Record<string, string[]> = {}
  for (const locale of locales) {
    await page.evaluate((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    await page.goto(path)
    await expect(page.locator('html')).toHaveAttribute('lang', locale)
    await expect(page.locator(ready).first()).toBeVisible()
    const found = await check()
    if (found.length) problems[locale] = found
  }
  expect(problems).toEqual({})
}

test('the installation page of an app fits a 320 px window in every language', async ({ page, owner }) => {
  test.setTimeout(180_000)
  const created = await page.request.post('/api/private/sites', {
    headers: owner.apiHeaders, data: { name: 'Narrow app', kind: 'app', timezone: 'UTC', retention_days: 365 },
  })
  expect(created.ok(), await created.text()).toBe(true)
  const app = await created.json() as { id: number; slug: string }
  const key = await page.request.post(`/api/private/sites/${app.id}/app/dsn-keys`, { headers: owner.apiHeaders, data: { label: 'Web', allowed_origins: [] } })
  expect(key.ok(), await key.text()).toBe(true)
  const path = `/app/${owner.orgSlug}/${app.slug}/settings/installation`
  await owner.login(page, path)
  await inEveryLanguage(page, path, '#app-dsn-title ~ div code', async () => {
    // The closed part of the page too.
    await page.evaluate(() => { document.querySelectorAll('details').forEach((details) => { details.open = true }) })
    // Code reads left to right in every language.
    const turned = await page.locator('main pre').evaluateAll((blocks) => blocks.filter((block) => getComputedStyle(block).direction !== 'ltr').map((block) => `not ltr: ${block.getAttribute('aria-label')}`))
    return [...await tooWide(page), ...await misnamed(page), ...turned]
  })
})

for (const enabled of [false, true]) {
  test(`account security with two-factor ${enabled ? 'on' : 'off'} fits a 320 px window in every language`, async ({ page, owner }) => {
    test.setTimeout(180_000)
    await page.route('**/api/private/me', async (route) => {
      const response = await route.fetch()
      const me = await response.json() as { user: object }
      await route.fulfill({ response, json: { ...me, user: { ...me.user, totp_enabled: enabled } } })
    })
    const path = '/app/account/security'
    await owner.login(page, path)
    await inEveryLanguage(page, path, 'main h1', async () => {
      const found = [...await tooWide(page), ...await misnamed(page)]
      const buttons = page.locator('main [data-slot=card-footer] button')
      for (let index = 0; index < (enabled ? 2 : 1); index++) {
        await buttons.nth(index).click()
        const dialog = page.getByRole('dialog')
        await expect(dialog).toBeVisible()
        if (await dialog.evaluate((element) => element.scrollWidth > element.clientWidth)) found.push(`dialog ${index}`)
        await page.keyboard.press('Escape')
        await expect(dialog).toHaveCount(0)
      }
      return found
    })
  })
}
