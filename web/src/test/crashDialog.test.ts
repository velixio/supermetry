import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { afterEach, expect, it, vi } from 'vitest'

import { pickerLocales } from '@/lib/i18n/manifest'
import { en } from '@/messages/en'

const directory = resolve(process.cwd(), '../internal/sentryingest')
const script = readFileSync(resolve(directory, 'dialog.js'), 'utf8')
const languages = JSON.parse(readFileSync(resolve(directory, 'dialog.json'), 'utf8'))

it('ships the translated defaults for each language', async () => {
  for (const lang of pickerLocales) {
    const flat = lang === 'en' ? null : (await import(`../messages/locales/${lang}.json`)).default
    const messages = languages[lang]
    expect(messages.lang).toBe(lang)
    for (const [key, value] of Object.entries(en.crashDialog)) {
      expect(messages[key]).toBe(flat ? flat[`main.crashDialog.${key}`] : value)
    }
    expect(messages.labelName).toBe(flat ? flat['main.auth.name'] : en.auth.name)
    expect(messages.labelEmail).toBe(flat ? flat['main.auth.email'] : en.auth.email)
    expect(messages.labelClose).toBe(flat ? flat['main.common.close'] : en.common.close)
  }
})

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  document.body.replaceChildren()
})

it('treats SDK options as text and submits only feedback to the script host', async ({ onTestFinished }) => {
  const previous = document.body.appendChild(document.createElement('button'))
  previous.focus()
  const element = document.createElement('script')
  const title = '</script><img src=x onerror=alert(1)>'
  const params = new URLSearchParams({
    dsn: 'https://key@other.example/42', eventId: 'a'.repeat(32), title, name: title,
    email: 'test@example.org', labelComments: title, successMessage: title, errorGeneric: 'Retry',
  })
  element.src = 'https://reports.example/api/embed/error-page/?' + params
  vi.spyOn(document, 'currentScript', 'get').mockReturnValue(element)
  // jsdom lacks the native modal lifecycle.
  const prototype = HTMLDialogElement.prototype
  const original = Object.getOwnPropertyDescriptors(prototype)
  onTestFinished(() => {
    for (const key of ['showModal', 'close'] as const) {
      if (original[key]) Object.defineProperty(prototype, key, original[key])
      else Reflect.deleteProperty(prototype, key)
    }
  })
  Object.defineProperties(prototype, {
    showModal: { configurable: true, value() { this.open = true } },
    close: { configurable: true, value() { this.open = false; this.dispatchEvent(new Event('close')) } },
  })
  const send = vi.fn().mockResolvedValueOnce({ ok: false }).mockResolvedValue({ ok: true })
  vi.stubGlobal('fetch', send)
  new Function('DIALOG_MESSAGES', script)(languages.en)
  const root = document.body.lastElementChild!.shadowRoot!
  expect(root.querySelector('dialog')!.open).toBe(true)
  expect(root.querySelector('h2')!.textContent).toBe(title)
  expect(root.querySelector('img')).toBeNull()
  const name = root.querySelector('input')!
  expect(root.activeElement).toBe(name)
  expect(name.value).toBe(title)
  const comments = root.querySelector('textarea')!
  expect(comments.labels[0]!.textContent).toBe(title)
  const submit = root.querySelector('button')!
  submit.click()
  expect(comments.validationMessage).toBe(languages.en.errorFormEntry)
  expect(send).not.toHaveBeenCalled()
  comments.value = '崩'.repeat(2000)
  comments.dispatchEvent(new Event('input'))
  expect(comments.value).toBe('崩'.repeat(1666))
  // Text added at the start of a full comment is refused, the end stays.
  comments.setRangeText('新', 0, 0, 'end')
  comments.dispatchEvent(new Event('input'))
  expect(comments.value).toBe('崩'.repeat(1666))
  expect(comments.selectionEnd).toBe(0)
  comments.setRangeText('ab新', 0, 0, 'end')
  comments.dispatchEvent(new Event('input'))
  expect(comments.value).toBe('ab' + '崩'.repeat(1666))
  expect(comments.selectionEnd).toBe(2)
  comments.value = '\uFFFD' + '崩'.repeat(1665)
  comments.setRangeText('新', 1, 1, 'end')
  comments.dispatchEvent(new Event('input'))
  expect(comments.value).toBe('\uFFFD' + '崩'.repeat(1665))
  comments.value = '崩'.repeat(1700)
  comments.dispatchEvent(new CompositionEvent('compositionend'))
  expect(comments.value).toBe('崩'.repeat(1666))
  comments.value = 'Crash & burn'
  comments.dispatchEvent(new Event('input'))
  submit.click()
  submit.click()
  expect(comments.readOnly).toBe(true)
  await vi.waitFor(() => expect(root.querySelector('[role=alert]')!.textContent).toBe('Retry'))
  expect(comments.readOnly).toBe(false)
  submit.click()
  await vi.waitFor(() => expect(root.querySelector('[role=status]')!.textContent).toBe(title))
  expect(root.querySelector('img')).toBeNull()
  expect(send).toHaveBeenCalledTimes(2)
  const [url, init] = send.mock.calls[0]!
  expect(url.origin + url.pathname).toBe('https://reports.example/api/embed/error-page/')
  expect([...url.searchParams.keys()]).toEqual(['dsn', 'eventId'])
  expect(Object.fromEntries(init.body)).toEqual({ email: 'test@example.org', comments: 'Crash & burn' })
  expect(init).toMatchObject({ method: 'POST', credentials: 'omit', redirect: 'error' })
  const close = root.querySelector('button')!
  expect(root.activeElement).toBe(close)
  close.click()
  expect(document.activeElement).toBe(previous)
})
