// English messages and language files as flat maps, for the language test and scripts/i18n.ts (not used by the app).
import { flattenCatalogue, type EnglishMessage, type MessageTree } from './catalogue'
import record from '../../messages/translated-from.json'

/** Every English message, keyed "catalogue.path.to.key"; messages/en.ts is the "main" catalogue. */
export function englishMessages(files: Record<string, Record<string, MessageTree>>): Map<string, EnglishMessage> {
  const out = new Map<string, EnglishMessage>()
  const entries = Object.entries(files).map(([path, module]) => [path.slice(path.lastIndexOf('/') + 1).replace(/\.ts$/, ''), module] as const)
  for (const [file, module] of entries.sort(([a], [b]) => (a === 'en' ? -1 : b === 'en' ? 1 : a.localeCompare(b)))) {
    flattenCatalogue(file === 'en' ? 'main' : file, module[file]!, out)
  }
  return out
}

/** Language files by code, from messages/locales/<code>.json. */
export function languageFiles(files: Record<string, Record<string, string | string[]>>): Record<string, Record<string, string | string[]>> {
  return Object.fromEntries(Object.entries(files).map(([path, flat]) => [path.slice(path.lastIndexOf('/') + 1).replace(/\.json$/, ''), flat]))
}

/** The English each message was last translated from (messages/translated-from.json); a difference means out of date. */
export function translatedFrom(): Record<string, string | string[]> {
  return record as Record<string, string | string[]>
}
