import { activeLocale } from '@/lib/i18n/intl'
import { ui } from '@/messages/ui'

// One formatter per interface language, created on first use so a language switch is picked up.
const formatters = new Map<string, Intl.DisplayNames | null>()

function regionNames(): Intl.DisplayNames | null {
  const locale = activeLocale()
  let names = formatters.get(locale)
  if (names === undefined) {
    try {
      names = new Intl.DisplayNames([locale, 'en'], { type: 'region' })
    } catch {
      names = null
    }
    formatters.set(locale, names)
  }
  return names
}

const isoCode = /^[A-Za-z]{2}$/

export function normalizeCountryCode(code: string): string | undefined {
  if (!isoCode.test(code)) return undefined
  return code.toUpperCase()
}

export function countryFlagSrc(code: string): string | undefined {
  return normalizeCountryCode(code) ? `/flags/${code.toLowerCase()}.svg` : undefined
}

export function countryName(code: string): string {
  if (!code) return ui.breakdown.unknown
  if (!isoCode.test(code)) return code
  try {
    const normalized = code.toUpperCase()
    const name = regionNames()?.of(normalized)
    return name && name.toUpperCase() !== normalized ? name : ui.breakdown.unknown
  } catch {
    return ui.breakdown.unknown
  }
}

export function countryLabel(code: string): string {
  return countryName(code)
}
