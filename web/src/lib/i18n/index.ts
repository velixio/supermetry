import { cloneMessages, mergeMessages, restoreMessages, type MessageTree } from './catalogue'
import { activeLocaleCode, isLocaleCode, isRightToLeft, setActiveLocaleCode, storageKey, type LocaleCode } from './intl'
import { manifest, type LocaleOverlay } from './manifest'
import { pseudoMessages } from './pseudo'

export { fmt, interpolate, isTemplateMessage } from './interpolate'
export type { MessageValues, TemplateMessage } from './interpolate'
export { activeLocale, activeLocaleCode, formatCurrency, formatDateTime, formatNumber, formatRelativeTime, isLocaleCode, isRightToLeft, weekStart } from './intl'
export type { LocaleCode } from './intl'
export { languageWordInEnglish, localeOptionLabel, manifest, pickerLocales } from './manifest'

// Each message module registers its live catalogue object. Translations are laid
// over those objects in place, so no component has to change how it reads text.
const live = new Map<string, MessageTree>()
const english = new Map<string, MessageTree>()
let overlay: LocaleOverlay = {}
let pseudo = false

function apply(name: string): void {
  const tree = live.get(name)
  const base = english.get(name)
  if (!tree || !base) return
  restoreMessages(tree, base)
  if (pseudo) mergeMessages(tree, pseudoMessages(base))
  else if (overlay[name]) mergeMessages(tree, overlay[name])
}

/** Called by each message module with its English catalogue; applies the active language right away. */
export function registerCatalogue(name: string, tree: object): void {
  live.set(name, tree as MessageTree)
  if (!english.has(name)) english.set(name, cloneMessages(tree as MessageTree))
  apply(name)
}

/** Names of the catalogues registered so far; the locale test uses it to prove none is left out. */
export function registeredCatalogues(): string[] {
  return [...live.keys()]
}

/** Loads the active language's messages and applies them. Call once before the first render. */
export async function initI18n(): Promise<LocaleCode> {
  const code = activeLocaleCode()
  const info = manifest[code]
  pseudo = Boolean(info.pseudo)
  overlay = pseudo ? {} : await info.load()
  for (const name of live.keys()) apply(name)
  if (typeof document !== 'undefined') {
    document.documentElement.lang = code === 'en-XA' ? 'en' : code
    document.documentElement.dir = isRightToLeft(code) ? 'rtl' : 'ltr'
  }
  return code
}

/** Switches the in-memory language (used by tests). Production switches by reloading. */
export async function switchLocale(code: LocaleCode): Promise<void> {
  setActiveLocaleCode(code)
  await initI18n()
}

export function storeLocalePreference(code: LocaleCode | ''): void {
  try {
    if (code === '') window.localStorage.removeItem(storageKey)
    else window.localStorage.setItem(storageKey, code)
  } catch {
    // Storage can be unavailable; the account preference still applies on the next sign-in.
  }
}

const previousKey = 'supermetry.locale.previous'
const reloadKey = 'supermetry.locale.reload'
let accountId = 0
let accountLocale: LocaleCode | '' = ''

/** Remembers the choice and reloads, because a few labels are captured when modules load. */
export function applyLocalePreference(code: LocaleCode | ''): void {
  try {
    // A profile request from before the save can finish after the reload.
    if (accountLocale && accountLocale !== code) window.sessionStorage.setItem(previousKey, `${accountId}:${accountLocale}`)
    else window.sessionStorage.removeItem(previousKey)
    window.sessionStorage.setItem(reloadKey, `${accountId}:${code}`)
  } catch {
    // A manual choice still works without session storage.
  }
  storeLocalePreference(code)
  window.location.reload()
}

/** Called only for a loaded profile. An omitted language confirms Browser default. */
export function syncAccountLocale(preference: string | undefined, userId = 0): void {
  accountId = userId
  accountLocale = isLocaleCode(preference) ? preference : ''
  const answer = `${userId}:${accountLocale}`
  try {
    const session = window.sessionStorage
    const previous = session.getItem(previousKey)
    if (previous === answer) return
    if (previous) session.removeItem(previousKey)

    const attempted = session.getItem(reloadKey)
    if (attempted && (attempted !== answer || activeLocaleCode() === accountLocale)) session.removeItem(reloadKey)
    if (!accountLocale) return

    const storage = window.localStorage
    if (storage.getItem(storageKey) !== accountLocale) {
      storage.setItem(storageKey, accountLocale)
      if (storage.getItem(storageKey) !== accountLocale) return
    }
    if (activeLocaleCode() === accountLocale || attempted === answer) return

    // Only reload if the next page can tell we already tried.
    session.setItem(reloadKey, answer)
    if (session.getItem(reloadKey) !== answer) return
  } catch {
    return
  }
  window.location.reload()
}
