import { choices, fmt, isTemplateMessage, placeholders } from './interpolate'

/** A catalogue: nested objects of strings and messages with values (fmt templates). A list of strings (for example step names) is allowed and is matched by position. */
export type MessageTree = { [key: string]: string | ((...args: never[]) => string) | MessageTree | string[] }

const isTree = (value: unknown): value is MessageTree => typeof value === 'object' && value !== null

/**
 * Overlays translated messages onto the live English catalogue in place. Only
 * keys that exist in English are applied, and only with the same kind of value, so
 * a translation can never add, remove or retype a message; anything it omits keeps
 * the English text.
 */
export function mergeMessages(target: MessageTree, source: MessageTree): void {
  for (const [key, value] of Object.entries(source)) {
    const existing = target[key]
    if (existing === undefined) continue
    if (isTemplateMessage(existing) && typeof value === 'string') target[key] = fmt(value, existing.prepare)
    else if (Array.isArray(existing) && Array.isArray(value)) target[key] = value
    else if (isTree(existing) && isTree(value) && !Array.isArray(existing)) mergeMessages(existing, value)
    else if (typeof existing === typeof value && typeof value !== 'function') target[key] = value
  }
}

/** A deep copy that keeps functions, used to restore English after a test. */
export function cloneMessages<T extends MessageTree>(tree: T): T {
  const copy: MessageTree = {}
  for (const [key, value] of Object.entries(tree)) copy[key] = isTree(value) ? cloneMessages(value) : value
  return copy as T
}

export function restoreMessages(target: MessageTree, original: MessageTree): void {
  for (const [key, value] of Object.entries(original)) {
    const existing = target[key]
    if (isTree(value) && isTree(existing)) restoreMessages(existing, value)
    else target[key] = value
  }
}

export type CatalogueProblem = { path: string; problem: 'missing' | 'extra' | 'type' | 'placeholders' | 'plural' | 'syntax'; detail?: string }

/** One English message as a translation file sees it: its text (or list) and, for a template, the values it may use. */
export type EnglishMessage = { english: string | string[]; names: string[]; template: boolean }

/** Flattens an English catalogue into "catalogue.path.to.key" entries, the keys of the language files. */
export function flattenCatalogue(name: string, tree: MessageTree, out = new Map<string, EnglishMessage>(), prefix = name): Map<string, EnglishMessage> {
  for (const [key, value] of Object.entries(tree)) {
    const path = `${prefix}.${key}`
    if (typeof value === 'string') out.set(path, { english: value, names: placeholders(value), template: false })
    else if (Array.isArray(value)) out.set(path, { english: value, names: [], template: false })
    else if (isTemplateMessage(value)) {
      const prepare = value.prepare as (...args: string[]) => Record<string, unknown>
      let names = placeholders(value.template)
      try { names = [...new Set([...names, ...Object.keys(prepare(...Array.from({ length: prepare.length }, () => '')))])].sort() } catch { /* keep the template's own names */ }
      out.set(path, { english: value.template, names, template: true })
    } else if (isTree(value)) flattenCatalogue(name, value, out, path)
  }
  return out
}

/** Checks one language file against English: every key, nothing extra, the same kind of value, known placeholders, valid plural forms. */
export function checkTranslation(english: Map<string, EnglishMessage>, flat: Record<string, string | string[]>, locale: string): CatalogueProblem[] {
  const problems: CatalogueProblem[] = []
  const categories = new Set<string>(new Intl.PluralRules(locale).resolvedOptions().pluralCategories)
  for (const [path, base] of english) {
    const value = flat[path]
    if (value === undefined) { problems.push({ path, problem: 'missing' }); continue }
    if (Array.isArray(base.english) !== Array.isArray(value)) { problems.push({ path, problem: 'type' }); continue }
    if (Array.isArray(base.english)) {
      if (base.english.length !== (value as string[]).length) problems.push({ path, problem: 'type', detail: 'list length' })
      continue
    }
    const text = value as string
    const found = choices(text)
    if (!found) { problems.push({ path, problem: 'syntax' }); continue }
    const used = placeholders(text)
    const own = placeholders(base.english)
    const ok = base.template && base.names.length > own.length
      ? used.every((n) => base.names.includes(n))
      : used.join(',') === own.join(',')
    if (!ok) problems.push({ path, problem: 'placeholders', detail: `${own.join(',')} vs ${used.join(',')}` })
    for (const choice of found) {
      if (choice.kind !== 'plural') continue
      const bad = choice.keys.filter((k) => !k.startsWith('=') && !categories.has(k))
      if (bad.length || !choice.keys.includes('other')) problems.push({ path, problem: 'plural', detail: `${choice.name}: ${choice.keys.join(' ')}` })
    }
  }
  for (const path of Object.keys(flat)) if (!english.has(path)) problems.push({ path, problem: 'extra' })
  return problems
}
