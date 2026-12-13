// Keeps the language files (src/messages/locales/<code>.json) in step with English (src/messages/*.ts).
//
//   bun scripts/i18n.ts status            what is missing or out of date, per language
//   bun scripts/i18n.ts todo [file]       writes the work list (default i18n-todo.json): every message a language lacks,
//                                         whose English changed since it was translated, or that fails the checks;
//                                         also drops keys English no longer has
//   bun scripts/i18n.ts apply [file]      reads the list back once each entry has a "translation", checks it and
//                                         writes the language files; then records the English it was made from
//
// The work list is meant for a translator or a Claude Code run: fill in "translation" for every entry, keeping
// {placeholders} and the plural/select structure of the English. See src/messages/README.md.
import { readdirSync, readFileSync, writeFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

import { checkTranslation, type EnglishMessage, type MessageTree } from '../src/lib/i18n/catalogue'
import { englishMessages } from '../src/lib/i18n/sources'

type Flat = Record<string, string | string[]>
type Entry = { english: string | string[]; names?: string[]; current?: string | string[]; problem?: string; translation?: string | string[] }
type Todo = Record<string, Record<string, Entry>>

const web = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const messagesDir = path.join(web, 'src/messages')
const localesDir = path.join(messagesDir, 'locales')
const recordFile = path.join(messagesDir, 'translated-from.json')

async function loadEnglish(): Promise<Map<string, EnglishMessage>> {
  const files: Record<string, Record<string, MessageTree>> = {}
  for (const file of readdirSync(messagesDir).filter((f) => f.endsWith('.ts') && !f.endsWith('.test.ts'))) {
    files[file] = await import(path.join(messagesDir, file))
  }
  return englishMessages(files)
}

const codes = () => readdirSync(localesDir).filter((f) => /^[a-z]{2}\.json$/.test(f)).map((f) => f.slice(0, 2)).sort()
const readJson = <T>(file: string): T => JSON.parse(readFileSync(file, 'utf8')) as T
const writeJson = (file: string, data: unknown) => writeFileSync(file, JSON.stringify(data, null, 2) + '\n')
const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)

/** Language file in English order, without keys English no longer has. */
function ordered(english: Map<string, EnglishMessage>, flat: Flat): Flat {
  const out: Flat = {}
  for (const key of english.keys()) if (flat[key] !== undefined) out[key] = flat[key]!
  return out
}

function work(english: Map<string, EnglishMessage>, record: Flat): Todo {
  const todo: Todo = {}
  for (const code of codes()) {
    const flat = readJson<Flat>(path.join(localesDir, `${code}.json`))
    const problems = new Map(checkTranslation(english, flat, code).filter((p) => p.problem !== 'extra').map((p) => [p.path, `${p.problem}${p.detail ? `: ${p.detail}` : ''}`]))
    const entries: Record<string, Entry> = {}
    for (const [key, m] of english) {
      const stale = flat[key] !== undefined && record[key] !== undefined && !same(record[key], m.english)
      if (!problems.has(key) && !stale) continue
      entries[key] = {
        english: m.english,
        ...(m.template && m.names.length ? { names: m.names } : {}),
        ...(flat[key] !== undefined ? { current: flat[key] } : {}),
        ...(stale ? { problem: 'English changed since translation' } : problems.get(key) !== 'missing' ? { problem: problems.get(key) } : {}),
      }
    }
    if (Object.keys(entries).length) todo[code] = entries
  }
  return todo
}

async function main() {
  const [command = 'status', file = path.join(web, 'i18n-todo.json')] = process.argv.slice(2)
  const english = await loadEnglish()
  const record = readJson<Flat>(recordFile)

  if (command === 'status' || command === 'todo') {
    if (command === 'todo') for (const code of codes()) {
      const target = path.join(localesDir, `${code}.json`)
      writeJson(target, ordered(english, readJson<Flat>(target)))
    }
    const todo = work(english, record)
    for (const code of codes()) console.log(`${code}: ${Object.keys(todo[code] ?? {}).length} to translate`)
    if (command === 'todo') {
      writeJson(file, todo)
      console.log(`Wrote ${path.relative(process.cwd(), file)}. Fill in "translation" for each entry, then run: bun scripts/i18n.ts apply`)
    }
    return
  }

  if (command === 'apply') {
    const todo = readJson<Todo>(file)
    const touched = new Set<string>()
    let rejected = 0
    for (const [code, entries] of Object.entries(todo)) {
      const target = path.join(localesDir, `${code}.json`)
      const flat = readJson<Flat>(target)
      for (const [key, entry] of Object.entries(entries)) {
        if (entry.translation === undefined || !english.has(key)) continue
        const trial = { ...flat, [key]: entry.translation }
        const problems = checkTranslation(new Map([[key, english.get(key)!]]), { [key]: trial[key]! }, code)
        if (problems.length) { rejected++; console.log(`${code} ${key}: ${problems.map((p) => `${p.problem} ${p.detail ?? ''}`).join('; ')}`); continue }
        flat[key] = entry.translation
        touched.add(key)
      }
      writeJson(target, ordered(english, flat))
    }
    // A message counts as translated from its current English once every language has a valid translation of it.
    const remaining = work(english, Object.fromEntries([...touched].map((k) => [k, english.get(k)!.english])))
    const open = new Set(Object.values(remaining).flatMap((entries) => Object.keys(entries)))
    for (const key of touched) if (!open.has(key)) record[key] = english.get(key)!.english
    writeJson(recordFile, Object.fromEntries([...english.keys()].filter((k) => record[k] !== undefined).map((k) => [k, record[k]!])))
    console.log(`Applied ${touched.size} messages, rejected ${rejected}.`)
    for (const code of codes()) console.log(`${code}: ${Object.keys(remaining[code] ?? {}).length} still to translate`)
    return
  }

  console.error('usage: bun scripts/i18n.ts status | todo [file] | apply [file]')
  process.exit(1)
}

await main()
