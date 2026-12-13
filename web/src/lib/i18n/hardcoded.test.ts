// @vitest-environment node
import { readdirSync, readFileSync, statSync } from 'node:fs'

import { describe, expect, it } from 'vitest'

import { findHardcodedText } from './hardcoded'
import baseline from './hardcoded-baseline.json'

const walk = (dir: string): string[] => readdirSync(dir).flatMap((name) => {
  const path = `${dir}/${name}`
  return statSync(path).isDirectory() ? walk(path) : [path]
})

describe('findHardcodedText', () => {
  it('reports JSX text and text attributes, not catalogue reads, symbols or class names', () => {
    const source = `
      export const A = () => <div className="flex gap-2" title="Close panel">
        Save changes {t.count} <span aria-label={t.label}>→ 12</span>
        <input placeholder={'Search sites'} />
      </div>`
    expect(findHardcodedText('a.tsx', source).map((f) => f.text)).toEqual(['Close panel', 'Save changes', 'Search sites'])
  })
})

describe('interface text in components', () => {
  const counts = new Map<string, number>()
  for (const file of walk('src').filter((f) => f.endsWith('.tsx') && !f.endsWith('.test.tsx') && !f.startsWith('src/test/'))) {
    counts.set(file, findHardcodedText(file, readFileSync(file, 'utf8')).length)
  }
  const allowed = baseline as Record<string, number>

  // Text written directly in a component cannot be translated. The baseline lists what is left to move into
  // src/messages; it may only shrink. After moving text, run: bun scripts/i18n-baseline.mjs
  it('adds no hard-coded text beyond the baseline', () => {
    const grown = [...counts].filter(([file, count]) => count > (allowed[file] ?? 0)).map(([file, count]) => `${file}: ${count} (baseline ${allowed[file] ?? 0})`)
    expect(grown, 'Read new interface text from a catalogue in src/messages instead of writing it in the component.').toEqual([])
  })

  it('keeps the baseline in step when text has been moved out', () => {
    const stale = Object.entries(allowed).filter(([file, count]) => (counts.get(file) ?? 0) < count).map(([file]) => file)
    expect(stale, 'Run: bun scripts/i18n-baseline.mjs').toEqual([])
  })
})
