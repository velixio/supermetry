// Run bun scripts/dialog.ts after translating the Sentry crash dialog.
import { writeFileSync } from 'node:fs'
import { en } from '../src/messages/en'
import { pickerLocales } from '../src/lib/i18n/manifest'

const defaults = { ...en.crashDialog, labelName: en.auth.name, labelEmail: en.auth.email, labelClose: en.common.close }
const shared: Record<string, string> = { labelName: 'auth.name', labelEmail: 'auth.email', labelClose: 'common.close' }
const languages: Record<string, Record<string, string>> = {}
for (const lang of pickerLocales) {
  const messages: Record<string, string> = { lang, ...defaults }
  if (lang !== 'en') {
    const flat = (await import(`../src/messages/locales/${lang}.json`)).default
    for (const key of Object.keys(defaults)) {
      const path = shared[key] ?? `crashDialog.${key}`
      messages[key] = flat[`main.${path}`]
      if (!messages[key]) throw new Error(`Missing ${lang} translation for ${path}`)
    }
  }
  languages[lang] = messages
}
writeFileSync(new URL('../../internal/sentryingest/dialog.json', import.meta.url), JSON.stringify(languages, null, 2) + '\n')
