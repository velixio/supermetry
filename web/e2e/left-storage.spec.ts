import { existsSync, mkdirSync, mkdtempSync, renameSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'

import { axeAvailable, blocking, describeViolations, runAxe } from './axe'
import { expect, test } from './fixtures'

// The real server looks into real folders here: a folder that is renamed is a disk that is not mounted.
test.use({ bypassCSP: true }) // axe is an inline script
let root = ''
test.beforeEach(() => { root = mkdtempSync(path.join(tmpdir(), 'supermetry-left-')) })
test.afterEach(() => rmSync(root, { recursive: true, force: true }))

test('a storage used before is added, confirmed, missed and given up', async ({ owner, page }) => {
  const folder = path.join(root, `old-${'x'.repeat(60)}`)
  mkdirSync(path.join(folder, 'replay', '999999', '2026-10-01'), { recursive: true })
  writeFileSync(path.join(folder, 'replay', '999999', '2026-10-01', '1.gz'), 'recording')
  await page.setViewportSize({ width: 320, height: 800 })
  const storagePage = `/app/${owner.orgSlug}/settings/replay-storage`
  await owner.login(page, storagePage)
  const section = page.getByRole('region', { name: 'Storages used before' })
  const item = section.getByRole('listitem').filter({ hasText: folder })
  const fits = async () => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320)
  const audit = async () => {
    if (axeAvailable) { const found = blocking(await runAxe(page)); expect(found, describeViolations(found)).toEqual([]) }
  }

  await page.getByRole('button', { name: 'Add a storage used before' }).press('Enter')
  const add = page.getByRole('dialog', { name: 'Add a storage used before' })
  await add.getByLabel('Folder', { exact: true }).fill(folder)
  await audit()
  await page.keyboard.press('Enter')
  await expect(item).toContainText('Not confirmed')
  await expect(add).toBeHidden()
  await expect(section).toContainText('1 storage needs your attention.')
  await fits()
  await audit()

  await item.getByRole('button', { name: 'Confirm this storage' }).press('Enter')
  const confirm = page.getByRole('alertdialog', { name: 'Is this storage yours?' })
  await expect(confirm).toContainText('Do not confirm a storage that another installation of Supermetry uses.')
  await confirm.getByRole('button', { name: 'Confirm this storage' }).press('Enter')
  await expect(item).toContainText('Deletions work')
  await expect(section).toContainText('Nothing needs your attention here.')
  await expect(item.getByRole('button')).toHaveCount(0)
  // The button is gone with the state, and the focus is still in the page.
  await expect.poll(() => page.evaluate(() => document.activeElement !== document.body)).toBe(true)

  // The folder is there, but not the disk with the recordings below it.
  const recordings = path.join(folder, 'replay')
  renameSync(recordings, path.join(root, 'recordings'))
  await page.goto(`/app/${owner.orgSlug}/health`)
  await expect(page.getByText('Deletions do not reach 1 storage that was used before.')).toBeVisible()
  await page.getByRole('link', { name: 'Open Replay storage' }).click()
  await expect(item).toContainText('Files missing')
  await expect(item).toContainText('earlier ones may not have reached the files')
  await expect(section).toContainText('1 storage needs your attention.')
  await fits()
  await audit()
  const filesGone = page.getByRole('alertdialog', { name: 'Are these files really gone?' })
  await item.getByRole('button', { name: 'The files are really gone' }).press('Enter')
  await expect(filesGone).toContainText(`these folders of ${folder}: replay.`)
  await expect(filesGone).toContainText('finished without deleting anything.')
  expect(await filesGone.evaluate((dialog) => dialog.scrollWidth - dialog.clientWidth)).toBeLessThanOrEqual(0)
  await fits()
  await audit()
  // The disk comes back while the dialog is open: the server refuses, and the reason stays although the dialog goes.
  renameSync(path.join(root, 'recordings'), recordings)
  await filesGone.getByRole('button', { name: 'The files are really gone' }).press('Enter')
  await expect(page.getByText('The missing files are not the ones shown here.')).toBeVisible()
  await expect(item).toContainText('Deletions work')
  await expect(filesGone).toBeHidden()

  renameSync(recordings, path.join(root, 'recordings'))
  await page.reload()
  await item.getByRole('button', { name: 'The files are really gone' }).press('Enter')
  await filesGone.getByRole('button', { name: 'The files are really gone' }).press('Enter')
  await expect(page.getByText('Supermetry no longer waits for these files.')).toBeVisible()
  await expect(item).toContainText('Deletions work')
  await expect.poll(() => page.evaluate(() => document.activeElement !== document.body)).toBe(true)

  renameSync(folder, `${folder}-unmounted`)
  await page.goto(`/app/${owner.orgSlug}/health`)
  await expect(page.getByText('Deletions do not reach 1 storage that was used before.')).toBeVisible()
  await fits()
  await page.getByRole('link', { name: 'Open Replay storage' }).click()
  await expect(item).toContainText('Not available')
  await expect(item).toContainText('Is the disk mounted?')
  expect(existsSync(folder)).toBe(false)

  await item.getByRole('button', { name: 'This storage no longer exists' }).press('Enter')
  const giveUp = page.getByRole('alertdialog', { name: 'Give up this storage?' })
  await expect(giveUp).toContainText('they are not made up for: delete those files yourself.')
  await expect(giveUp.getByRole('button', { name: 'Give up this storage' })).toBeDisabled()
  await giveUp.getByRole('textbox').fill(folder)
  // Also a long place stays inside the dialog.
  expect(await giveUp.evaluate((dialog) => dialog.scrollWidth - dialog.clientWidth)).toBeLessThanOrEqual(0)
  await audit()
  await fits()
  await giveUp.getByRole('button', { name: 'Give up this storage' }).press('Enter')
  await expect(section).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Add a storage used before' })).toBeVisible()
})
