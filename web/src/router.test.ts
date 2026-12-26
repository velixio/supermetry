import { describe, expect, it } from 'vitest'

import { parseSearch, stringifySearch } from './router'

describe('dashboard URL serialization', () => {
  it('round-trips filters as repeated plain query parameters', () => {
    const encoded = stringifySearch({
      period: '30d',
      f: ['country:is:IN', 'browser:is:Chrome'],
    })

    expect(encoded).toBe(
      '?period=30d&f=country%3Ais%3AIN&f=browser%3Ais%3AChrome',
    )
    expect(parseSearch(encoded)).toEqual({
      period: '30d',
      f: ['country:is:IN', 'browser:is:Chrome'],
    })
  })

  it('keeps text that is valid JSON, also in a list', () => {
    for (const text of ['[1]', '{}', '{"a":1}', '[ 1, 2 ]', '{ "b": 1.0 }', '[true]']) {
      expect(parseSearch(stringifySearch({ q: text }))).toEqual({ q: text })
      expect(parseSearch(stringifySearch({ cursors: [text] }))).toEqual({ cursors: [text] })
    }
  })

  it('reads lists of several values and the words true and false', () => {
    expect(parseSearch('?cursors=a&cursors=b&live=true&include_imported=false')).toEqual({
      cursors: ['a', 'b'], live: true, include_imported: false,
    })
  })

  it('parses one filter as an array', () => {
    expect(parseSearch('?f=country%3Ais%3AIN')).toEqual({
      f: ['country:is:IN'],
    })
  })
})
