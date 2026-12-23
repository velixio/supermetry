import { readFile } from 'node:fs/promises'

import { expect, test } from '@playwright/test'
import ts from 'typescript'

// The copy helper alone, in every browser engine: a server without HTTPS has no Clipboard API, and the older copy
// command differs between engines. The page is made up here, so nothing of the dashboard is involved.
test.beforeEach(async ({ page }) => {
  const source = await readFile('src/lib/clipboard.ts', 'utf8')
  const { outputText } = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } })
  await page.route('http://copy.test/**', (route) => route.request().url().endsWith('.js')
    ? route.fulfill({ contentType: 'text/javascript', body: outputText })
    : route.fulfill({ contentType: 'text/html', body: `<!doctype html>
      <div id="dialog"><button>Copy</button><input aria-label="Inside"></div><output></output>
      <textarea aria-label="Paste here"></textarea>
      <script type="module">
        import { copyText } from './clipboard.js'
        // Like an open dialog, this takes the focus back at once.
        const dialog = document.querySelector('#dialog')
        window.trap = (event) => { if (!dialog.contains(event.target)) dialog.querySelector('button').focus() }
        document.addEventListener('focusin', window.trap)
        document.querySelector('button').addEventListener('click', async () => {
          document.querySelector('output').textContent = String(await copyText('one\\n  <two> \\u00e9\\n'))
        })
      </script>` }))
  await page.goto('http://copy.test/')
})

test('copies without the Clipboard API and keeps the focus', async ({ page }) => {
  expect(await page.evaluate(() => window.isSecureContext)).toBe(false)
  const button = page.getByRole('button', { name: 'Copy' })
  await button.focus()
  await page.keyboard.press('Enter')
  await expect(page.locator('output')).toHaveText('true')
  await expect(button).toBeFocused()

  await page.evaluate(() => document.removeEventListener('focusin', (window as unknown as { trap: EventListener }).trap))
  const target = page.getByLabel('Paste here')
  await target.focus()
  await page.keyboard.press('ControlOrMeta+V')
  await expect(target).toHaveValue('one\n  <two> é\n')
})

test('says so when the browser refuses to copy', async ({ page }) => {
  await page.evaluate(() => { document.execCommand = () => false })
  await page.getByRole('button', { name: 'Copy' }).click()
  await expect(page.locator('output')).toHaveText('false')
})
