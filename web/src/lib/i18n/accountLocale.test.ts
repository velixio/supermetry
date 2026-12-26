import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { storageKey } from './intl'

describe('syncAccountLocale', () => {
  let applyLocalePreference: typeof import('./index').applyLocalePreference
  let syncAccountLocale: typeof import('./index').syncAccountLocale
  let setActiveLocaleCode: typeof import('./intl').setActiveLocaleCode
  const reload = vi.fn()

  beforeEach(async () => {
    vi.resetModules()
    const i18n = await import('./index')
    applyLocalePreference = i18n.applyLocalePreference
    syncAccountLocale = i18n.syncAccountLocale
    setActiveLocaleCode = (await import('./intl')).setActiveLocaleCode
    setActiveLocaleCode('en')
    vi.stubGlobal('window', { localStorage, sessionStorage, location: { reload } })
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
    sessionStorage.clear()
    reload.mockClear()
  })

  it('follows a return to the first language after the account confirms a manual change', () => {
    syncAccountLocale('fr')
    applyLocalePreference('de')
    syncAccountLocale('de')
    expect(localStorage.getItem(storageKey)).toBe('de')
    expect(reload).toHaveBeenCalledTimes(2)

    syncAccountLocale('fr')
    syncAccountLocale('fr')
    expect(localStorage.getItem(storageKey)).toBe('fr')
    expect(reload).toHaveBeenCalledTimes(3)
  })

  it('follows another tab back to the previous language after a manual choice and reload', async () => {
    setActiveLocaleCode('fr')
    syncAccountLocale('fr')
    applyLocalePreference('de')
    expect(reload).toHaveBeenCalledTimes(1)

    vi.resetModules()
    const page = await import('./index')
    expect((await import('./intl')).activeLocaleCode()).toBe('de')
    localStorage.setItem(storageKey, 'fr')
    page.syncAccountLocale('fr')
    expect(reload).toHaveBeenCalledTimes(2)
  })

  it('keeps a manual choice while the server still returns the old language', () => {
    syncAccountLocale('fr')
    applyLocalePreference('de')
    syncAccountLocale('fr')
    syncAccountLocale('fr')
    expect(localStorage.getItem(storageKey)).toBe('de')
    expect(reload).toHaveBeenCalledTimes(2)
  })

  it('protects a manual choice even when the original account language needed no reload', () => {
    setActiveLocaleCode('fr')
    localStorage.setItem(storageKey, 'fr')
    syncAccountLocale('fr')
    applyLocalePreference('de')
    syncAccountLocale('fr')
    expect(localStorage.getItem(storageKey)).toBe('de')
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it('goes back to the language of the browser once when chosen by hand', () => {
    syncAccountLocale('de')
    applyLocalePreference('')
    syncAccountLocale('')
    syncAccountLocale('')
    expect(localStorage.getItem(storageKey)).toBeNull()
    expect(reload).toHaveBeenCalledTimes(2)
  })

  it('follows French again after the server confirms Browser default by omitting the language', () => {
    syncAccountLocale('fr')
    setActiveLocaleCode('fr')
    applyLocalePreference('')
    setActiveLocaleCode('en')
    syncAccountLocale('fr')
    expect(localStorage.getItem(storageKey)).toBeNull()
    syncAccountLocale(undefined)
    expect(reload).toHaveBeenCalledTimes(2)
    syncAccountLocale('fr')
    expect(localStorage.getItem(storageKey)).toBe('fr')
    expect(reload).toHaveBeenCalledTimes(3)
  })

  it('repairs storage changed by another tab while this tab still shows French', () => {
    setActiveLocaleCode('fr')
    localStorage.setItem(storageKey, 'fr')
    syncAccountLocale('fr')
    localStorage.setItem(storageKey, 'de')
    syncAccountLocale('fr')
    expect(localStorage.getItem(storageKey)).toBe('fr')
  })

  it('reloads a second tab even when the first tab already updated storage', () => {
    setActiveLocaleCode('fr')
    localStorage.setItem(storageKey, 'de')
    syncAccountLocale('de')
    syncAccountLocale('de')
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it('allows another reload after the tab has shown the requested language', () => {
    syncAccountLocale('fr')
    setActiveLocaleCode('fr')
    syncAccountLocale('fr')
    expect(reload).toHaveBeenCalledTimes(1)

    setActiveLocaleCode('de')
    syncAccountLocale('fr')
    expect(reload).toHaveBeenCalledTimes(2)
  })

  it('stops ignoring the old answer even if another device chose a third language', () => {
    syncAccountLocale('fr')
    applyLocalePreference('de')
    syncAccountLocale('es')
    expect(localStorage.getItem(storageKey)).toBe('es')
    syncAccountLocale('fr')
    expect(localStorage.getItem(storageKey)).toBe('fr')
    expect(reload).toHaveBeenCalledTimes(4)
  })

  it('follows fr, de, fr on another device even if the display stays stuck', () => {
    for (const code of ['fr', 'de', 'fr']) {
      syncAccountLocale(code)
      syncAccountLocale(code)
      expect(localStorage.getItem(storageKey)).toBe(code)
    }
    expect(reload).toHaveBeenCalledTimes(3)
  })

  it('does not ignore the previous language on signing in to another account', () => {
    syncAccountLocale('fr', 1)
    applyLocalePreference('de')
    setActiveLocaleCode('de')
    syncAccountLocale('fr', 2)
    expect(localStorage.getItem(storageKey)).toBe('fr')
    setActiveLocaleCode('fr')
    syncAccountLocale('de', 1)
    expect(localStorage.getItem(storageKey)).toBe('de')
    expect(reload).toHaveBeenCalledTimes(4)
  })

  it.each(['', 'unknown'])('leaves a stored language alone for account language "%s"', (value) => {
    localStorage.setItem(storageKey, 'de')
    syncAccountLocale(value)
    expect(localStorage.getItem(storageKey)).toBe('de')
    expect(reload).not.toHaveBeenCalled()
  })

  it('changes nothing when the profile omits the language', () => {
    localStorage.setItem(storageKey, 'de')
    syncAccountLocale(undefined)
    expect(localStorage.getItem(storageKey)).toBe('de')
    expect(reload).not.toHaveBeenCalled()
  })

  it('follows the test language once', () => {
    syncAccountLocale('en-XA')
    syncAccountLocale('en-XA')
    setActiveLocaleCode('en-XA')
    syncAccountLocale('en-XA')
    expect(localStorage.getItem(storageKey)).toBe('en-XA')
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it.each(['localStorage', 'sessionStorage'])('does not reload when %s is blocked', (key) => {
    Object.defineProperty(window, key, { get() { throw new Error('blocked') } })
    syncAccountLocale('fr')
    syncAccountLocale('fr')
    expect(reload).not.toHaveBeenCalled()
  })

  it.each(['localStorage', 'sessionStorage'])('does not loop when %s silently drops writes', (key) => {
    Object.defineProperty(window, key, { value: {
      getItem: () => null,
      setItem: () => {},
      removeItem: () => {},
    } })
    syncAccountLocale('fr')
    syncAccountLocale('fr')
    expect(reload.mock.calls.length).toBeLessThanOrEqual(1)
  })

  it.each(['localStorage', 'sessionStorage'])('does not loop when %s is full', (key) => {
    Object.defineProperty(window, key, { value: {
      getItem: () => null,
      setItem: () => { throw new Error('full') },
    } })
    syncAccountLocale('fr')
    syncAccountLocale('fr')
    expect(reload.mock.calls.length).toBeLessThanOrEqual(1)
  })
})
