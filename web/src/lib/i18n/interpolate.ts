// A small message formatter with no dependency. Templates use a subset of ICU MessageFormat:
//   {name}                                   a value
//   {count, plural, one {# item} other {# items}}   plural forms from Intl.PluralRules (=N for exact numbers; # is the count)
//   {name, select, a {…} none {…} other {…}}        a choice; empty, null and undefined select "none", booleans "true"/"false"
// Branches may contain further placeholders and choices.

import { activeLocale } from './intl'

export type MessageValue = string | number | boolean | null | undefined
export type MessageValues = Record<string, MessageValue>

/** Index of the brace that closes the one at `open`, or -1. */
function closing(text: string, open: number): number {
  let depth = 0
  for (let i = open; i < text.length; i++) {
    if (text[i] === '{') depth++
    else if (text[i] === '}' && --depth === 0) return i
  }
  return -1
}

/** "one {…} other {…}" as [key, body] pairs. */
function branches(text: string): Array<[string, string]> {
  const out: Array<[string, string]> = []
  let i = 0
  while (i < text.length) {
    const key = /^\s*(=?[\w-]+)\s*\{/.exec(text.slice(i))
    if (!key) break
    const open = i + key[0].length - 1
    const close = closing(text, open)
    if (close < 0) break
    out.push([key[1]!, text.slice(open + 1, close)])
    i = close + 1
  }
  return out
}

const choicePattern = /^\s*(\w+)\s*,\s*(plural|select)\s*,([\s\S]*)$/

function render(template: string, values: MessageValues, locale: string, count?: string): string {
  let out = ''
  let i = 0
  while (i < template.length) {
    const ch = template[i]!
    if (ch === '#' && count !== undefined) { out += count; i++; continue }
    if (ch !== '{') { out += ch; i++; continue }
    const close = closing(template, i)
    if (close < 0) { out += template.slice(i); break }
    const inner = template.slice(i + 1, close)
    const whole = template.slice(i, close + 1)
    i = close + 1
    const plain = /^\s*(\w+)\s*$/.exec(inner)
    if (plain) {
      const name = plain[1]!
      out += name in values ? String(values[name] ?? '') : whole
      continue
    }
    const choice = choicePattern.exec(inner)
    if (!choice) { out += whole; continue }
    const [, name, kind, rest] = choice as unknown as [string, string, 'plural' | 'select', string]
    const forms = new Map(branches(rest))
    const value = values[name]
    if (kind === 'plural') {
      const n = Number(value)
      const chosen = forms.get(`=${n}`) ?? forms.get(new Intl.PluralRules(locale).select(n)) ?? forms.get('other') ?? ''
      out += render(chosen, values, locale, Number.isFinite(n) ? new Intl.NumberFormat(locale).format(n) : String(value))
    } else {
      const key = value === null || value === undefined || value === '' ? 'none' : String(value)
      out += render(forms.get(key) ?? forms.get('other') ?? '', values, locale, count)
    }
  }
  return out
}

export function interpolate(template: string, values: MessageValues = {}, locale: string = activeLocale()): string {
  return render(template, values, locale)
}

/** Placeholder names a template uses, including those of plurals, choices and their branches, for the catalogue test. */
export function placeholders(template: string): string[] {
  const names = new Set<string>()
  const walk = (text: string) => {
    for (let i = text.indexOf('{'); i >= 0; i = text.indexOf('{', i + 1)) {
      const close = closing(text, i)
      if (close < 0) return
      const inner = text.slice(i + 1, close)
      const plain = /^\s*(\w+)\s*$/.exec(inner)
      const choice = choicePattern.exec(inner)
      if (plain) names.add(plain[1]!)
      else if (choice) {
        names.add(choice[1]!)
        for (const [, body] of branches(choice[3]!)) walk(body)
      }
      i = close
    }
  }
  walk(template)
  return [...names].sort()
}

/** Every plural and select in a template, with its branch keys, for the catalogue test. Returns null if braces do not balance. */
export function choices(template: string): Array<{ name: string; kind: 'plural' | 'select'; keys: string[] }> | null {
  const found: Array<{ name: string; kind: 'plural' | 'select'; keys: string[] }> = []
  let balanced = true
  const walk = (text: string) => {
    for (let i = text.indexOf('{'); i >= 0; i = text.indexOf('{', i + 1)) {
      const close = closing(text, i)
      if (close < 0) { balanced = false; return }
      const choice = choicePattern.exec(text.slice(i + 1, close))
      if (choice) {
        const list = branches(choice[3]!)
        found.push({ name: choice[1]!, kind: choice[2] as 'plural' | 'select', keys: list.map(([k]) => k) })
        for (const [, body] of list) walk(body)
      }
      i = close
    }
  }
  walk(template)
  if ((template.match(/\{/g) ?? []).length !== (template.match(/\}/g) ?? []).length) balanced = false
  return balanced ? found : null
}

/** A message whose text is a translatable template; `prepare` turns the call's arguments into its values. */
export type TemplateMessage<A extends unknown[]> = ((...args: A) => string) & {
  template: string
  prepare: (...args: A) => MessageValues
}

/**
 * Declares a message with logic (plural forms, optional parts) as a template, so translations stay plain text:
 * fmt('{n, plural, one {# match} other {# matches}}', (n: number) => ({ n })).
 */
export function fmt<A extends unknown[]>(template: string, prepare: (...args: A) => MessageValues): TemplateMessage<A> {
  const message = ((...args: A) => interpolate(message.template, prepare(...args))) as TemplateMessage<A>
  message.template = template
  message.prepare = prepare
  return message
}

export const isTemplateMessage = (value: unknown): value is TemplateMessage<never[]> =>
  typeof value === 'function' && typeof (value as { template?: unknown }).template === 'string'
