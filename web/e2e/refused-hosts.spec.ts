import { axeAvailable, blocking, describeViolations, runAxe } from './axe'
import { expect, test } from './fixtures'

test.use({ bypassCSP: true })

test('a refused host is named on the installation page and can be allowed', async ({ page, request, owner }) => {
  const send = (host: string) => request.post('/api/public/v1/events', { data: { site: owner.sitePublicID, name: 'pageview', url: `https://${host}/` } })
  const long = `${'a-very-long-name-'.repeat(3)}x.${'another-long-name-'.repeat(3)}x.strangers.example`
  for (const host of ['www.site1.test', 'www.site1.test', long, '127.0.0.1', 'localhost']) expect((await send(host)).status()).toBe(400)

  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}/settings/installation`)
  const refused = page.getByRole('region', { name: 'Refused events' })
  await expect(refused.getByRole('listitem')).toHaveCount(2)
  await expect(refused.getByRole('listitem').first()).toContainText('www.site1.test')
  await expect(refused.getByRole('link')).toHaveCount(0)
  await page.setViewportSize({ width: 320, height: 800 })
  await refused.scrollIntoViewIfNeeded()
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320)
  if (axeAvailable) {
    const violations = blocking(await runAxe(page))
    expect(violations, describeViolations(violations)).toEqual([])
  }

  await refused.getByRole('button', { name: 'Allow www.site1.test' }).click()
  await page.getByRole('alertdialog', { name: 'Is this your own site?' }).getByRole('button', { name: 'Yes, allow it' }).click()
  await expect(page.getByText('www.site1.test is an allowed domain now.')).toBeFocused()
  await expect(refused.getByRole('listitem')).toHaveCount(1)
  await expect.poll(async () => (await send('www.site1.test')).status()).toBe(202)
})
