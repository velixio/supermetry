import type { MessageTree } from './catalogue'
import type { LocaleCode } from './intl'

/** Translated messages per catalogue name: "main" (messages/en.ts) and lazily loaded ones such as "dashEdit". */
export type LocaleOverlay = Record<string, MessageTree>

export type LocaleInfo = {
  code: LocaleCode
  label: string
  nativeName: string
  /** Country whose flag marks the language in pickers (public/flags/<flag>.svg). */
  flag?: string
  /** False until a native speaker has reviewed the machine-assisted first translation. */
  reviewed: boolean
  pseudo?: boolean
  load: () => Promise<LocaleOverlay>
}

/** A language file is flat ("catalogue.path.to.key" -> text, or a list); this nests it by catalogue for the overlay. */
export function nestMessages(flat: Record<string, string | string[]>): LocaleOverlay {
  const overlay: LocaleOverlay = {}
  for (const [path, value] of Object.entries(flat)) {
    const [catalogue, ...keys] = path.split('.')
    let node: MessageTree = (overlay[catalogue!] ??= {})
    for (const key of keys.slice(0, -1)) node = (node[key] ??= {}) as MessageTree
    node[keys.at(-1)!] = value
  }
  return overlay
}

// One JSON file per language (messages/locales/<code>.json), loaded only when that language is used.
function loadLocale(code: string): () => Promise<LocaleOverlay> {
  return async () => nestMessages((await import(`../../messages/locales/${code}.json`)).default)
}

export const manifest: Record<LocaleCode, LocaleInfo> = {
  en: { code: 'en', label: 'English', nativeName: 'English', flag: 'us', reviewed: true, load: async () => ({}) },
  'en-XA': { code: 'en-XA', label: 'Pseudo-locale (longer text)', nativeName: 'Ƥśéüđö', reviewed: false, pseudo: true, load: async () => ({}) },
  es: { code: 'es', label: 'Spanish', nativeName: 'Español', flag: 'es', reviewed: false, load: loadLocale('es') },
  de: { code: 'de', label: 'German', nativeName: 'Deutsch', flag: 'de', reviewed: false, load: loadLocale('de') },
  bn: { code: 'bn', label: 'Bengali', nativeName: 'বাংলা', flag: 'bd', reviewed: false, load: loadLocale('bn') },
  hi: { code: 'hi', label: 'Hindi', nativeName: 'हिन्दी', flag: 'in', reviewed: false, load: loadLocale('hi') },
  ru: { code: 'ru', label: 'Russian', nativeName: 'Русский', flag: 'ru', reviewed: false, load: loadLocale('ru') },
  zh: { code: 'zh', label: 'Chinese (Simplified)', nativeName: '简体中文', flag: 'cn', reviewed: false, load: loadLocale('zh') },
  fr: { code: 'fr', label: 'French', nativeName: 'Français', flag: 'fr', reviewed: false, load: loadLocale('fr') },
  pt: { code: 'pt', label: 'Portuguese (Brazil)', nativeName: 'Português (Brasil)', flag: 'br', reviewed: false, load: loadLocale('pt') },
  it: { code: 'it', label: 'Italian', nativeName: 'Italiano', flag: 'it', reviewed: false, load: loadLocale('it') },
  nl: { code: 'nl', label: 'Dutch', nativeName: 'Nederlands', flag: 'nl', reviewed: false, load: loadLocale('nl') },
  pl: { code: 'pl', label: 'Polish', nativeName: 'Polski', flag: 'pl', reviewed: false, load: loadLocale('pl') },
  tr: { code: 'tr', label: 'Turkish', nativeName: 'Türkçe', flag: 'tr', reviewed: false, load: loadLocale('tr') },
  id: { code: 'id', label: 'Indonesian', nativeName: 'Bahasa Indonesia', flag: 'id', reviewed: false, load: loadLocale('id') },
  ja: { code: 'ja', label: 'Japanese', nativeName: '日本語', flag: 'jp', reviewed: false, load: loadLocale('ja') },
  ko: { code: 'ko', label: 'Korean', nativeName: '한국어', flag: 'kr', reviewed: false, load: loadLocale('ko') },
  ar: { code: 'ar', label: 'Arabic', nativeName: 'العربية', flag: 'ae', reviewed: false, load: loadLocale('ar') },
}

/**
 * How a language is listed in pickers: its own name, then its English name, so a reader who switched to a language
 * they cannot read can still find their way back. English is listed once.
 */
export function localeOptionLabel(code: LocaleCode): string {
  const info = manifest[code]
  return info.nativeName === info.label ? info.nativeName : `${info.nativeName} — ${info.label}`
}

/** "Language" in English, shown next to the translated word so the picker can be found from any language. */
export const languageWordInEnglish = 'Language'

/** Languages offered in the picker; the pseudo-locale is for testing only. */
export const pickerLocales: LocaleCode[] = ['en', 'es', 'de', 'fr', 'pt', 'it', 'nl', 'pl', 'tr', 'ru', 'ar', 'hi', 'bn', 'id', 'zh', 'ja', 'ko']
