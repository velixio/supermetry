import { mkdirSync } from 'node:fs'

import { expect, test } from './fixtures'

const screenshotDir = 'e2e/screenshots/i18n'

async function noHorizontalOverflow(page: import('@playwright/test').Page, label: string) {
  await expect
    .poll(() => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth), { message: `${label} must not scroll horizontally` })
    .toBeLessThanOrEqual(0)
}

test('the pseudo-locale lengthens text without breaking layouts at 390 px', async ({ page, owner }) => {
  mkdirSync(screenshotDir, { recursive: true })
  await page.addInitScript(() => window.localStorage.setItem('supermetry.locale', 'en-XA'))
  await page.setViewportSize({ width: 390, height: 844 })
  const root = `/app/${owner.orgSlug}/${owner.siteSlug}`
  await owner.login(page, root)
  await expect(page.locator('html')).toHaveAttribute('lang', 'en')
  // Catalogue text is accented, padded and bracketed, so untranslated spots stand out.
  // The dashboard h1 is the project name (user data), so check the header's page label, which comes from the catalogue.
  await expect(page.getByRole('banner')).toContainText('[')
  for (const [path, label] of [
    ['', 'dashboard'], ['/sessions', 'sessions'], ['/settings/general', 'site settings'], ['/settings/notifications', 'notifications'],
    ['/revenue', 'revenue'], ['/links', 'links'], ['/cohorts', 'cohorts'],
  ] as const) {
    await page.goto(`${root}${path}`)
    await expect(page.locator('main').first()).toBeVisible()
    await page.waitForTimeout(400)
    await noHorizontalOverflow(page, label)
    if (path === '') await page.screenshot({ path: `${screenshotDir}/pseudo-dashboard-390.png`, fullPage: true })
  }
  await page.goto('/app/account/profile')
  await expect(page.locator('#interface-language')).toBeVisible()
  await noHorizontalOverflow(page, 'account profile')
  await page.screenshot({ path: `${screenshotDir}/pseudo-account-390.png`, fullPage: true })
})

test.describe('the language of the account', () => {
  // In a hook and not in a `finally`: an error here is reported next to the error of the test and
  // does not replace it. The browser's own storage goes away with the page of the test.
  test.afterEach(async ({ page, owner }) => {
    const cleared = await page.request.patch('/api/private/me', { headers: owner.apiHeaders, data: { preferences: { locale: '' } } })
    expect(cleared.ok(), await cleared.text()).toBe(true)
  })

  test('the account language preference is applied after sign in', async ({ page, owner }) => {
    await owner.login(page, '/app/account/profile')
    // The page has its profile now. Before that, its request could already read the new language, and
    // the app would reload at the same moment as this test.
    await expect(page.locator('label[for="interface-language"]')).toHaveText('Interface language')
    const saved = await page.request.patch('/api/private/me', { headers: owner.apiHeaders, data: { preferences: { locale: 'en-XA' } } })
    expect(saved.ok(), await saved.text()).toBe(true)
    const documents: string[] = []
    page.on('request', (request) => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) documents.push(request.url())
    })
    // Loading the profile makes the app follow the stored preference and reload once. That can start
    // before the page's "load" event, and would then abort a reload that still waits for the event.
    await page.reload({ waitUntil: 'commit' })
    await expect.poll(() => documents.length, { message: 'the app reloads by itself', timeout: 15_000 }).toBe(2)
    await page.waitForFunction(() => window.localStorage.getItem('supermetry.locale') === 'en-XA', undefined, { timeout: 15_000 })
    await expect(page.locator('label[for="interface-language"]')).toHaveText(/^\[/, { timeout: 15_000 })
    await page.waitForLoadState('load')
    expect(documents, 'one reload by the test and one by the app').toHaveLength(2)
  })
})

for (const [locale, word] of [['de', /Analyse|Verhalten|Konversion/], ['es', /Análisis|Comportamiento|Conversión/], ['bn', /বিশ্লেষণ|আচরণ|রূপান্তর/]] as const) {
  test(`${locale} renders translated text, the right lang attribute and no overflow at 390 px`, async ({ page, owner }) => {
    await page.addInitScript((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    await page.setViewportSize({ width: 1440, height: 900 })
    const root = `/app/${owner.orgSlug}/${owner.siteSlug}`
    await owner.login(page, root)
    await expect(page.locator('html')).toHaveAttribute('lang', locale)
    // The desktop sidebar carries catalogue text; on a phone it lives in a closed drawer.
    await expect(page.locator('body')).toContainText(word)
    await page.setViewportSize({ width: 390, height: 844 })
    for (const path of ['', '/sessions', '/settings/general', '/revenue']) {
      await page.goto(`${root}${path}`)
      await expect(page.locator('main').first()).toBeVisible()
      await page.waitForTimeout(400)
      await noHorizontalOverflow(page, `${locale} ${path || 'dashboard'}`)
    }
    mkdirSync(screenshotDir, { recursive: true })
    await page.goto(root)
    await page.waitForTimeout(500)
    await page.screenshot({ path: `${screenshotDir}/${locale}-dashboard-390.png`, fullPage: true })
  })
}
