import { describe, expect, it } from 'vitest'

// @ts-expect-error a build script without types
import { importCircles } from '../scripts/import-circles.mjs'

const chunk = (file: string, imports: string[] = [], dynamicImports: string[] = []) => ({ file, imports, dynamicImports })

describe('importCircles', () => {
  it('finds two files that import each other, once', () => {
    const manifest = { page: chunk('page.js', ['a']), a: chunk('a.js', ['b']), b: chunk('b.js', ['a']), other: chunk('other.js', ['b']) }
    expect(importCircles(manifest)).toEqual([['a.js', 'b.js', 'a.js']])
  })

  it('finds a longer circle', () => {
    const manifest = { a: chunk('a.js', ['b']), b: chunk('b.js', ['c']), c: chunk('c.js', ['a']) }
    expect(importCircles(manifest)).toEqual([['a.js', 'b.js', 'c.js', 'a.js']])
  })

  it('accepts a file that several others share, and a circle through a dynamic import', () => {
    const manifest = { page: chunk('page.js', ['a', 'b']), a: chunk('a.js', ['shared']), b: chunk('b.js', ['shared']), shared: chunk('shared.js', [], ['page']) }
    expect(importCircles(manifest)).toEqual([])
  })
})
