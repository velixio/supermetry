import { describe, expect, it } from 'vitest'

import { registeredCatalogues } from '@/lib/i18n'
import { checkTranslation, type MessageTree } from '@/lib/i18n/catalogue'
import { englishMessages, languageFiles, translatedFrom } from '@/lib/i18n/sources'

// One file per language, messages/locales/<code>.json: "catalogue.path.to.key" -> translation.
// English lives in the catalogues (messages/*.ts); scripts/i18n.ts lists what is missing or out of date.
const englishFiles = import.meta.glob<Record<string, MessageTree>>('../*.ts', { eager: true })
const english = englishMessages(englishFiles)
const languages = languageFiles(import.meta.glob<Record<string, string | string[]>>('./*.json', { eager: true, import: 'default' }))

describe('English catalogues', () => {
  it('each export the object named after the file and register it for translation', () => {
    const names = Object.keys(englishFiles).map((path) => path.slice(3, -3)).map((file) => (file === 'en' ? 'main' : file))
    expect(names.length).toBeGreaterThan(10)
    expect(registeredCatalogues()).toEqual(expect.arrayContaining(names))
  })

  it('never put a dot in a key, because the language files join paths with dots', () => {
    const dotted = (node: unknown): string[] => node && typeof node === 'object' && !Array.isArray(node)
      ? Object.entries(node).flatMap(([key, value]) => [...key.includes('.') ? [key] : [], ...dotted(value)])
      : []
    expect(Object.values(englishFiles).flatMap((module) => Object.values(module)).flatMap(dotted)).toEqual([])
  })

  it('record which English every translation was made from', () => {
    const record = translatedFrom()
    const stale = [...english].filter(([path, m]) => record[path] !== undefined && JSON.stringify(record[path]) !== JSON.stringify(m.english)).map(([path]) => path)
    expect(stale, 'English changed since these were translated: run bun scripts/i18n.ts todo').toEqual([])
  })
})

const buttonNames = [
  ['mainGithubStars', 'erase', 'eraseRow'],
  ['mainLinks', 'pixelCopyUrl', 'pixelCopyImageUrl'],
  ['importWizard.undo', 'action', 'actionFor'],
  ['importWizard.history', 'review', 'reviewFor'],
  ['uiFlows.invitations', 'resend', 'resendAria'],
  ['uiFlows.invitations', 'revoke', 'revokeAria'],
  ['uiFlows.members', 'remove', 'removeAria'],
  ['uiFlows.admin', 'signInAs', 'signInAsAria'],
  ['uiAccount.sessions', 'revoke', 'revokeAria'],
  ['uiAccount.sessions', 'revoke', 'revokeCurrent'],
  ['uiSettings.mcp', 'copy', 'blockLabel'],
  ['uiAlerts.channels', 'test', 'sendTest'],
  ['mainGithubStars', 'copy', 'copyLabel'],
  ['appsMoreIssues.comments', 'delete', 'deleteLabel'],
  ['appsMoreIssues.merge', 'unmerge', 'unmergeLabel'],
  ['dashboardView', 'viewAll', 'viewAllLabel'],
  ['mainLinks', 'pixelOpen', 'pixelOpenLabel'],
  ['pagesSiteSites.list', 'delete', 'deleteLabel'],
] as const

it.each(['en', ...Object.keys(languages)])('%s includes the visible button label in its accessible name', (code) => {
  const message = (key: string) => {
    const value = code === 'en' ? english.get(key)?.english : languages[code]![key]
    expect(typeof value, key).toBe('string')
    return String(value).toLocaleLowerCase(code)
  }
  for (const [group, label, name] of buttonNames) {
    const key = `${group}.${name}`
    expect.soft(message(key), key).toContain(message(`${group}.${label}`))
  }
  for (const key of english.keys()) {
    if (!key.endsWith('Named')) continue
    const label = key.slice(0, -'Named'.length)
    if (english.has(label)) expect.soft(message(key), key).toContain(message(label))
  }
})

describe.each(Object.keys(languages))('%s', (code) => {
  const flat = languages[code]!

  it('translates every English message with matching placeholders and valid plural forms', () => {
    expect(checkTranslation(english, flat, code), 'run bun scripts/i18n.ts todo').toEqual([])
  })

  it('translates rather than copying English for most strings', () => {
    let total = 0
    let same = 0
    for (const [path, m] of english) {
      if (typeof m.english !== 'string') continue
      total += 1
      if (flat[path] === m.english) same += 1
    }
    // Brand names, units and codes legitimately stay identical; a copied file does not.
    expect(same / total).toBeLessThan(0.25)
  })
})

describe('de', () => {
  it('uses Ereignis for analytics events during setup and retention changes', () => {
    for (const key of ['install.stepVerify', 'install.waitingTitle', 'install.receivingTitle', 'install.quietTitle', 'admin.noEventsYet', 'site.lowerBody', 'site.bothRetention']) {
      expect(languages.de![`uiFlows.${key}`]).toMatch(/ereignis/i)
    }
  })

  it('addresses the reader as "Sie" in every text', () => {
    const informal = Object.entries(languages.de!).filter(([, value]) => [value].flat().some((text) => /(?<![\p{L}])(du|dich|dir|dein\p{L}*)(?![\p{L}])/iu.test(text)))
    expect(informal.map(([path]) => path)).toEqual([])
  })
})
