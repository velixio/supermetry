import { afterEach, describe, expect, it } from 'vitest'

import { checkTranslation, cloneMessages, flattenCatalogue, mergeMessages, restoreMessages, type MessageTree } from './catalogue'
import { initI18n, localeOptionLabel, manifest, pickerLocales, registerCatalogue, switchLocale } from './index'
import { fmt, interpolate, placeholders } from './interpolate'
import { activeLocale, detectBrowserLocale, formatCurrency, formatNumber, formatRelativeTime, isRightToLeft, setActiveLocaleCode, weekStart } from './intl'
import { pseudoMessages, pseudoString } from './pseudo'

describe('interpolate', () => {
  it('fills named placeholders and leaves unknown ones visible', () => {
    expect(interpolate('Hello {name}, {missing}', { name: 'Ana' }, 'en')).toBe('Hello Ana, {missing}')
  })

  it('picks plural forms per language, including exact matches and #', () => {
    const template = '{count, plural, =0 {No items} one {# item} other {# items}}'
    expect(interpolate(template, { count: 0 }, 'en')).toBe('No items')
    expect(interpolate(template, { count: 1 }, 'en')).toBe('1 item')
    expect(interpolate(template, { count: 1200 }, 'en')).toBe('1,200 items')
    expect(interpolate(template, { count: 1200 }, 'de')).toBe('1.200 items')
  })

  it('uses a language with more plural categories', () => {
    const template = '{n, plural, one {# день} few {# дня} many {# дней} other {# дня}}'
    expect(interpolate(template, { n: 2 }, 'ru')).toBe('2 дня')
    expect(interpolate(template, { n: 5 }, 'ru')).toBe('5 дней')
    expect(interpolate(template, { n: 21 }, 'ru')).toBe('21 день')
  })

  it('lists the placeholders a template uses', () => {
    expect(placeholders('Hi {name}, {count, plural, one {# a} other {# b}}')).toEqual(['count', 'name'])
  })
})

describe('catalogue merging', () => {
  const english = (): MessageTree => ({ title: 'Title', nested: { a: 'A', fn: (n: number) => `n=${n}` }, only: 'English only' })

  it('overlays matching keys and keeps English for omitted ones', () => {
    const live = english()
    mergeMessages(live, { title: 'Titel', nested: { a: 'Ä' } })
    expect(live).toMatchObject({ title: 'Titel', nested: { a: 'Ä' }, only: 'English only' })
    expect(typeof (live.nested as MessageTree).fn).toBe('function')
  })

  it('ignores keys English does not have and values of another type', () => {
    const live = english()
    mergeMessages(live, { extra: 'x', title: (() => 'no') as never })
    expect(live.extra).toBeUndefined()
    expect(live.title).toBe('Title')
  })

  it('restores English after an overlay', () => {
    const live = english()
    const original = cloneMessages(live)
    mergeMessages(live, { title: 'Titel' })
    restoreMessages(live, original)
    expect(live.title).toBe('Title')
  })

  it('applies a translated template to a message with values, keeping its arguments', () => {
    const live = { count: fmt('{n, plural, one {# match} other {# matches}}', (n: number) => ({ n })) } as unknown as MessageTree
    mergeMessages(live, { count: '{n, plural, one {# Treffer} other {# Treffer}}' })
    expect((live.count as unknown as (n: number) => string)(3)).toBe('3 Treffer')
  })

  it('reports missing, extra, retyped, placeholder, plural and syntax problems in a language file', () => {
    const base = {
      a: 'Hi {name}', b: 'B', list: ['x', 'y'],
      c: fmt('{n, plural, one {# item} other {# items}}', (n: number) => ({ n })),
      d: fmt('{count} {lower}', (count: number, label: string) => ({ count, label, lower: label.toLowerCase() })),
      e: 'E',
    } as unknown as MessageTree
    const english = flattenCatalogue('x', base)
    const bad = { 'x.a': 'Hallo', 'x.list': 'flat', 'x.c': '{n, plural, one {#} few {#}}', 'x.d': '{count} {label}', 'x.e': 'E {', 'x.z': 'extra' }
    const problems = checkTranslation(english, bad, 'de').map((p) => `${p.path}:${p.problem}`).sort()
    expect(problems).toEqual(['x.a:placeholders', 'x.b:missing', 'x.c:plural', 'x.e:syntax', 'x.list:type', 'x.z:extra'])
  })
})

describe('templates', () => {
  it('nests choices and placeholders inside plural and select branches', () => {
    const t = 'Revoke {browser} session{ip, select, none {} other { at {ip}}}'
    expect(interpolate(t, { browser: 'Firefox', ip: '' }, 'en')).toBe('Revoke Firefox session')
    expect(interpolate(t, { browser: 'Firefox', ip: '10.0.0.1' }, 'en')).toBe('Revoke Firefox session at 10.0.0.1')
    expect(interpolate('{c, select, none {an issue} other {{c, plural, one {# issue} other {# issues}}}}', { c: null }, 'en')).toBe('an issue')
    expect(interpolate('{c, select, none {an issue} other {{c, plural, one {# issue} other {# issues}}}}', { c: 2 }, 'en')).toBe('2 issues')
    expect(placeholders(t)).toEqual(['browser', 'ip'])
  })

  it('uses the Arabic plural forms', () => {
    const t = '{n, plural, zero {لا شيء} one {واحد} two {اثنان} few {# قليلة} many {# كثيرة} other {# أخرى}}'
    expect(interpolate(t, { n: 12 }, 'ar-u-nu-latn')).toBe('12 كثيرة')
    expect(interpolate(t, { n: 3 }, 'ar-u-nu-latn')).toBe('3 قليلة')
  })
})

describe('pseudo-locale', () => {
  it('accents letters, pads by about 40 percent and keeps placeholders intact', () => {
    const text = 'Save {name} now'
    const out = pseudoString(text)
    expect(out.startsWith('[') && out.endsWith(']')).toBe(true)
    expect(out).toContain('{name}')
    expect(out.length).toBeGreaterThanOrEqual(Math.round(text.length * 1.4))
    expect(out).not.toContain('Save')
    expect(placeholders(out)).toEqual(['name'])
  })

  it('transforms nested strings and function results', () => {
    const out = pseudoMessages({ a: 'Hello', n: { f: (count: number) => `${count} items` } } as MessageTree)
    expect(out.a).toContain('é')
    expect(((out.n as MessageTree).f as (c: number) => string)(3)).toMatch(/^\[3 /)
  })
})

describe('live catalogue switching', () => {
  afterEach(async () => {
    await switchLocale('en')
  })

  it('applies the pseudo-locale in place and restores English', async () => {
    const tree = { greeting: 'Welcome', deep: { label: 'Open' } }
    registerCatalogue('i18n-test', tree)
    await switchLocale('en-XA')
    expect(tree.greeting).not.toBe('Welcome')
    expect(tree.deep.label).toMatch(/^\[/)
    await switchLocale('en')
    expect(tree).toEqual({ greeting: 'Welcome', deep: { label: 'Open' } })
    expect(document.documentElement.lang).toBe('en')
    await initI18n()
  })
})

describe('locale helpers', () => {
  afterEach(() => setActiveLocaleCode('en'))

  it('lists every picker language with a flag and its English name, so readers can switch back', () => {
    for (const code of pickerLocales) {
      expect(manifest[code].flag, code).toMatch(/^[a-z]{2}$/)
      expect(manifest[code].label, code).toMatch(/^[A-Za-z ()]+$/)
    }
    expect(localeOptionLabel('de')).toBe('Deutsch — German')
    expect(localeOptionLabel('zh')).toBe('简体中文 — Chinese (Simplified)')
    expect(localeOptionLabel('en')).toBe('English')
  })

  it('detects the first shipped browser language', () => {
    expect(detectBrowserLocale(['sv-SE', 'de-AT', 'en'])).toBe('de')
    expect(detectBrowserLocale(['fr-CA', 'en'])).toBe('fr')
    expect(detectBrowserLocale(['pt-PT'])).toBe('pt')
    expect(detectBrowserLocale(['ar-EG', 'en'])).toBe('ar')
    expect(detectBrowserLocale(['bn-BD', 'en'])).toBe('bn')
    expect(detectBrowserLocale(['bn-IN'])).toBe('bn')
    expect(detectBrowserLocale(['hi-IN', 'en'])).toBe('hi')
    expect(detectBrowserLocale(['ru-RU'])).toBe('ru')
    expect(detectBrowserLocale(['zh-CN', 'en'])).toBe('zh')
    expect(detectBrowserLocale(['ja'])).toBe('ja')
    expect(detectBrowserLocale(['sv'])).toBe('en')
  })

  it('writes Arabic right to left and every other language left to right', () => {
    expect(isRightToLeft('ar')).toBe(true)
    expect(pickerLocales.filter((code) => isRightToLeft(code))).toEqual(['ar'])
  })

  it('formats numbers, currency and relative time in the active language', () => {
    setActiveLocaleCode('de')
    expect(activeLocale()).toBe('de')
    expect(formatNumber(1234.5)).toBe('1.234,5')
    expect(formatCurrency(1234.5, 'EUR')).toMatch(/1\.234,50\s€/)
    expect(formatRelativeTime(-2, 'day')).toBe('vor 2 Tagen')
    setActiveLocaleCode('en')
    expect(formatNumber(1234.5)).toBe('1,234.5')
    setActiveLocaleCode('bn')
    expect(activeLocale()).toBe('bn-u-nu-latn')
    expect(formatNumber(1234567)).toBe('12,34,567')
  })

  it('knows the first day of the week per locale', () => {
    expect(weekStart('en-US')).toBe(0)
    expect(weekStart('de')).toBe(1)
    expect(weekStart('es')).toBe(1)
  })
})

describe('accessible names', () => {
  it('contain the visible text of the button in every language', () => {
    const files = import.meta.glob<Record<string, string>>('../../messages/locales/*.json', { eager: true, import: 'default' })
    const missing = Object.entries(files).flatMap(([file, messages]) => Object.keys(messages)
      .filter((key) => key.endsWith('Named'))
      .map((key) => [messages[key.slice(0, -'Named'.length)], messages[key]] as const)
      .filter(([visible, name]) => visible && !name.toLocaleLowerCase().includes(visible.toLocaleLowerCase()))
      .map(([visible, name]) => `${file}: "${visible}" is not in "${name}"`))
    expect(Object.keys(files)).toHaveLength(16)
    expect(missing).toEqual([])
  })
})
