import { authenticatedAuditRoutes, axeAvailable, axeMissing, blocking, describeViolations, publicAuditRoutes, runAxe } from './axe'
import { expect, test, type Owner } from './fixtures'
import type { Page, Request } from '@playwright/test'

// Runs axe on every listed route in the default (light) and the dark theme. Serious and critical
// violations fail the test; moderate and minor ones are printed. Run with: bunx playwright test a11y-routes
test.use({ bypassCSP: true })
test.skip(!axeAvailable, axeMissing)

/**
 * Loads a page and waits until it is complete and shows what it should. Pages of a project keep the
 * live stream open, so the network never becomes idle there: this waits for every other request.
 */
async function settle(page: Page, route: string, heading: string, load: () => Promise<unknown>, signedIn = true) {
  const open = new Set<Request>()
  const failed: string[] = []
  let lastChange = Date.now()
  page.on('request', (request) => {
    if (new URL(request.url()).pathname === '/api/private/realtime/stream') return
    open.add(request)
    lastChange = Date.now()
  })
  const done = (request: Request) => { if (open.delete(request)) lastChange = Date.now() }
  page.on('requestfinished', done)
  page.on('requestfailed', (request) => {
    done(request)
    // The browser itself ends requests that the page does not need any more.
    const reason = request.failure()?.errorText
    if (counts(request) && reason !== 'net::ERR_ABORTED') failed.push(`${reason} ${request.url()}`)
  })
  page.on('response', (response) => {
    if (response.status() < 400 || !counts(response.request())) return
    const { pathname } = new URL(response.url())
    // A public page asks once who is signed in.
    if (!signedIn && response.status() === 401 && pathname === '/api/private/me') return
    failed.push(`${response.status()} ${pathname}`)
  })
  await load()
  await expect(page).toHaveURL((url) => url.pathname === route)
  await expect(page.getByRole('heading', { level: 1, name: heading, exact: true })).toBeVisible()
  // As long as for networkidle: no request for half a second.
  await expect.poll(() => open.size === 0 && Date.now() - lastChange >= 500, { timeout: 15_000 }).toBe(true)
  await expect(page.locator('[aria-busy="true"], [aria-label^="Loading "], [data-slot="skeleton"]')).toHaveCount(0, { timeout: 10_000 })
  await expect(page.getByText(/^\s*Loading\b/).filter({ visible: true })).toHaveCount(0, { timeout: 10_000 })
  expect(failed, 'requests that failed').toEqual([])
}

const counts = (request: Request) =>
  request.resourceType() === 'script' || new URL(request.url()).pathname.startsWith('/api/private/')

async function createApp(page: Page, owner: Owner, name: string): Promise<string> {
  const created = await page.request.post('/api/private/sites', {
    headers: owner.apiHeaders,
    data: { name, kind: 'app', timezone: 'UTC', retention_days: 365 },
  })
  expect(created.status(), await created.text()).toBe(201)
  return (await created.json() as { slug: string }).slug
}

for (const theme of ['light', 'dark'] as const) {
  test.describe(`axe, ${theme} theme`, () => {
    test.beforeEach(async ({ page }) => {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: 'reduce' })
      await page.addInitScript((value) => {
        try { window.localStorage.setItem('theme', value) } catch { /* ignore */ }
      }, theme)
    })

    for (const [route, heading] of publicAuditRoutes) {
      test(`public ${route}`, async ({ page }) => {
        await settle(page, route, heading, () => page.goto(route), false)
        const violations = await runAxe(page)
        console.log(`AXE ${theme} ${route} ${violations.length} violation(s)`)
        expect(blocking(violations), describeViolations(blocking(violations))).toEqual([])
      })
    }

    for (const [template, heading] of authenticatedAuditRoutes) {
      test(`app ${template}`, async ({ page, owner }) => {
        const appName = `Audit ${theme} ${template.split('/').pop()}`
        const app = template.includes('{app}') ? await createApp(page, owner, appName) : ''
        const route = template.replace('{org}', owner.orgSlug).replace('{site}', owner.siteSlug).replace('{app}', app)
        await settle(page, route, heading.replace('{name}', app ? appName : 'Site 1'), () => owner.login(page, route))
        const violations = await runAxe(page)
        console.log(`AXE ${theme} ${template} ${violations.length} violation(s)`)
        expect(blocking(violations), describeViolations(blocking(violations))).toEqual([])
      })
    }
  })
}
