import { randomUUID } from 'node:crypto'
import type { Locator, Page } from '@playwright/test'

import { blocking, describeViolations, runAxe } from './axe'
import { expect, test as base } from './fixtures'

type Project = {
  id: number
  name: string
  settings: string
  path: string
  patch(data: Record<string, unknown>): Promise<void>
  check(choice: 'keep' | 'totals', days: number): Promise<{ detail_removal_starts_at?: string }>
}

// The shared project keeps everything forever. Give each test its own finite period and deletion clock.
const test = base.extend<{ project: Project }>({
  project: async ({ request, owner, baseURL }, use) => {
    const headers = { ...owner.apiHeaders, Origin: baseURL! }
    const name = `Retention ${randomUUID().slice(0, 8)}`
    const created = await request.post('/api/private/sites', {
      headers, data: { name, hosts: ['retention.test'], timezone: 'UTC', retention_days: 365 },
    })
    expect(created.status()).toBe(201)
    const { id, slug } = await created.json()
    const path = `/api/private/sites/${id}`
    try {
      await use({
        id, name, path, settings: `/app/${owner.orgSlug}/${slug}/settings/general`,
        async patch(data) {
          expect((await request.patch(path, { headers, data })).ok()).toBe(true)
        },
        async check(choice, days) {
          const response = await request.get(path, { headers })
          expect(response.ok()).toBe(true)
          const site = await response.json()
          expect(site).toMatchObject({ detail_retention: choice, retention_days: days })
          return site
        },
      })
    } finally {
      expect((await request.delete(path, { headers })).ok()).toBe(true)
    }
  },
})

function controls(page: Page) {
  const card = page.getByRole('region', { name: 'After the retention period' })
  const dialog = page.getByRole('alertdialog')
  return {
    card, dialog,
    keep: card.getByRole('radio', { name: 'Keep totals and visit details' }),
    totals: card.getByRole('radio', { name: 'Keep totals only' }),
    save: card.getByRole('button', { name: 'Save changes After the retention period' }),
    cancel: dialog.getByRole('button', { name: 'Cancel' }),
    confirm: dialog.getByRole('button', { name: 'Keep totals only' }),
  }
}

async function confirmChange(page: Page, button: Locator, path: string, seen: number, status = 200) {
  const pending = page.waitForResponse(response => new URL(response.url()).pathname === path && response.request().method() === 'PATCH')
  await button.click()
  const response = await pending
  expect(response.request().postDataJSON()).toMatchObject({
    confirm_detail_removal: true, seen_retention_days: seen,
    ...(path.includes('/admin/') ? { seen_detail_retention: 'totals', retention_days: 30 } : { detail_retention: 'totals' }),
  })
  expect(response.status()).toBe(status)
  if (status === 409) expect(await response.json()).toMatchObject({ code: 'detail_removal_confirmation_required' })
}

test('only confirmation starts the wait for deletion, and keeping details again needs no confirmation', async ({ page, owner, project }) => {
  await project.patch({ detail_retention: 'keep' })
  await owner.login(page, project.settings)
  const { card, keep, totals, save, dialog, cancel, confirm } = controls(page)
  await expect(keep).toBeChecked()
  await totals.click()
  for (const dismiss of ['Cancel', 'Escape']) {
    await save.click()
    await expect(dialog).toHaveAccessibleName('Keep totals only after 365 days?')
    await expect(cancel).toBeFocused()
    if (dismiss === 'Cancel') await cancel.click()
    else await page.keyboard.press('Escape')
    await expect(dialog).toBeHidden()
    await project.check('keep', 365)
  }

  await save.click()
  await confirmChange(page, confirm, project.path, 365)
  const site = await project.check('totals', 365)
  expect(site.detail_removal_starts_at).toBeTruthy()
  const date = new Intl.DateTimeFormat('en-US', { timeZone: 'UTC', dateStyle: 'medium' }).format(new Date(site.detail_removal_starts_at!))
  const notice = card.getByText(`Deletion starts after ${date}.`, { exact: false })
  await expect(notice).toBeVisible()
  await keep.click()
  await save.click()
  await expect(card.getByText('Project settings saved.', { exact: true })).toBeVisible()
  await expect(dialog).toBeHidden()
  await expect(notice).toBeHidden()
  await project.check('keep', 365)
})

test('a changed period needs a fresh confirmation in project settings', async ({ page, owner, project }) => {
  await project.patch({ detail_retention: 'keep' })
  await owner.login(page, project.settings)
  const { totals, save, dialog, cancel, confirm } = controls(page)
  await totals.click()
  await save.click()
  await expect(dialog).toHaveAccessibleName('Keep totals only after 365 days?')
  await project.patch({ retention_days: 90 })
  await confirmChange(page, confirm, project.path, 365, 409)
  await expect(dialog).toHaveAccessibleName('Keep totals only after 90 days?')
  await expect(dialog).toContainText('Its retention period now: 90 days')
  await expect(cancel).toBeFocused()
  await project.check('keep', 90)
  await confirmChange(page, confirm, project.path, 90)
  await expect(dialog).toBeHidden()
  await project.check('totals', 90)
})

test('admin shortening a totals period must confirm again after a conflict and after Cancel', async ({ page, owner, project }) => {
  await owner.login(page, '/app/admin/sites')
  await page.getByLabel('Search', { exact: true }).fill(project.name)
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  const period = page.getByLabel(`Retention for ${project.name}`, { exact: true })
  await expect(period).toHaveValue('365')
  await period.selectOption('30')
  const save = page.getByRole('button', { name: `Save: Retention for ${project.name}` })
  const { dialog, cancel } = controls(page)
  const lower = dialog.getByRole('button', { name: 'Lower retention' })
  const path = `/api/private/admin/sites/${project.id}`
  await save.click()
  await expect(dialog).toHaveAccessibleName('Lower retention to 30 days?')
  await expect(dialog).toContainText('deletes the details of all days older than 30 days')
  await project.patch({ retention_days: 90, confirm_detail_removal: true, seen_retention_days: 365 })
  await confirmChange(page, lower, path, 365, 409)
  await expect(dialog).toContainText('Its retention period now: 90 days')
  await project.check('totals', 90)
  await cancel.click()
  await expect(dialog).toBeHidden()
  await project.check('totals', 90)
  await save.click()
  await expect(dialog).toContainText('deletes the details of all days older than 30 days')
  await project.check('totals', 90)
  await confirmChange(page, lower, path, 90)
  await expect(page.getByText(`Retention updated for ${project.name}.`)).toBeVisible()
  await project.check('totals', 30)
})

test('a viewer can read the choice but cannot change it', async ({ page, request, owner, project, baseURL }) => {
  const headers = { ...owner.apiHeaders, Origin: baseURL! }
  const email = `retention-${randomUUID()}@supermetry.test`
  const password = randomUUID()
  const invitation = await request.post(`/api/private/orgs/${owner.orgId}/invitations`, {
    headers, data: { email, role: 'viewer', site_ids: [project.id] },
  })
  expect(invitation.ok()).toBe(true)
  const token = new URL((await invitation.json()).link).searchParams.get('token')
  const accepted = await request.post(`/api/private/invitations/${token}/accept`, {
    headers: { Origin: baseURL! }, data: { name: 'Retention viewer', password },
  })
  expect(accepted.ok()).toBe(true)
  const { user_id } = await accepted.json()
  try {
    const login = await page.request.post('/api/private/auth/login', { headers: { Origin: baseURL! }, data: { email, password } })
    expect(login.ok()).toBe(true)
    await page.goto(project.settings)
    const { card, totals, keep } = controls(page)
    await expect(totals).toBeChecked()
    await expect(totals).toBeDisabled()
    await expect(keep).toBeDisabled()
    await expect(card.getByRole('button', { name: /Save/ })).toHaveCount(0)
  } finally {
    const removed = await request.delete(`/api/private/admin/users/${user_id}`, { headers, data: { email, erase_owned_orgs: false } })
    expect(removed.ok()).toBe(true)
  }
})

test.describe('with the accessibility scanner', () => {
  test.use({ bypassCSP: true }) // axe is an inline script

  test('at 320 px the warning can be read and confirmed with the keyboard alone', async ({ page, owner, project }) => {
    await page.setViewportSize({ width: 320, height: 640 })
    await project.patch({ detail_retention: 'keep' })
    await owner.login(page, project.settings)
    const { card, keep, totals, save, dialog, cancel, confirm } = controls(page)
    await expect(keep).toBeChecked()
    for (let i = 0; i < 80; i++) {
      if (await keep.evaluate(el => el === document.activeElement)) break
      await page.keyboard.press('Tab')
    }
    await expect(keep).toBeFocused()
    // The choice follows the focus only while the key is down, as with a real key press.
    await page.keyboard.press('ArrowUp', { delay: 100 })
    await expect(totals).toBeChecked()
    await page.keyboard.press('Tab')
    await expect(save).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(cancel).toBeFocused()
    await expect(dialog.getByRole('heading')).toBeInViewport({ ratio: 1 })
    await expect(dialog.getByRole('listitem').first()).toBeInViewport({ ratio: 1 })
    const body = dialog.locator('[data-slot="overlay-body"]')
    expect(await body.evaluate(el => el.scrollWidth <= el.clientWidth && document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    const issues = blocking(await runAxe(page))
    expect(issues, describeViolations(issues)).toEqual([])
    await page.keyboard.press('End')
    await expect(dialog.getByRole('listitem').last()).toBeInViewport({ ratio: 1 })
    await expect(cancel).toBeInViewport({ ratio: 1 })
    await page.keyboard.press('Tab')
    await expect(confirm).toBeFocused()
    await expect(confirm).toBeInViewport({ ratio: 1 })
    await page.keyboard.press('Enter')
    await expect(dialog).toBeHidden()
    await expect(card.getByText('Project settings saved.', { exact: true })).toBeVisible()
    await project.check('totals', 365)
  })
})
