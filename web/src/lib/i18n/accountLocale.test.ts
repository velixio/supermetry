import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { applyLocalePreference, syncAccountLocale } from './index'
import { storageKey } from './intl'

describe('syncAccountLocale', () => {
  const reload = vi.fn()

  beforeEach(() => {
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

  it('keeps a manual choice while the server still returns the old language', () => {
    syncAccountLocale('fr')
    applyLocalePreference('de')
    syncAccountLocale('fr')
    syncAccountLocale('fr')
    expect(localStorage.getItem(storageKey)).toBe('de')
    expect(reload).toHaveBeenCalledTimes(2)
  })

  it('protects a manual choice even when the original account language needed no reload', () => {
    localStorage.setItem(storageKey, 'fr')
    syncAccountLocale('fr')
    applyLocalePreference('de')
    syncAccountLocale('fr')
    expect(localStorage.getItem(storageKey)).toBe('de')
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it('goes back to the language of the browser once when the account has none', () => {
    syncAccountLocale('de')
    syncAccountLocale('')
    syncAccountLocale('')
    expect(localStorage.getItem(storageKey)).toBeNull()
    expect(reload).toHaveBeenCalledTimes(2)
  })

  it('changes nothing before the profile is there', () => {
    localStorage.setItem(storageKey, 'de')
    syncAccountLocale(undefined)
    expect(localStorage.getItem(storageKey)).toBe('de')
    expect(reload).not.toHaveBeenCalled()
  })

  it('follows the test language once', () => {
    syncAccountLocale('en-XA')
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
