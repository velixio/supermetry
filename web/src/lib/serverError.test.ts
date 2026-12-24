import { readFileSync } from 'node:fs'
import path from 'node:path'

import { describe, expect, it } from 'vitest'

import { serverErrors } from '@/messages/serverErrors'

import { serverErrorText } from './serverError'

const codes = JSON.parse(readFileSync(path.resolve(process.cwd(), '../internal/problemcode/codes.json'), 'utf8')) as string[][]

describe('serverErrors', () => {
  // The locale tests then require each text in every language.
  it('has a text for each code of the server, and no others', () => {
    expect(Object.keys(serverErrors).sort()).toEqual(codes.map(([code]) => code).sort())
  })

  it('has a value for each one in the texts of the server', () => {
    for (const [code, ...texts] of codes) {
      const names = [...new Set(texts.join(' ').match(/\{[a-z_]+\}/g) ?? [])].filter((name) => name !== '{any}')
      expect([code, typeof serverErrors[code as keyof typeof serverErrors]]).toEqual([code, names.length ? 'function' : 'string'])
    }
  })
})

describe('serverErrorText', () => {
  it('puts the values into the text', () => {
    expect(serverErrorText({ code: 'issue_not_found', detail: 'issue not found' })).toBe('This issue was not found.')
    expect(serverErrorText({ code: 'link_limit', params: { count: '500' } })).toBe('A project can have at most 500 links.')
    expect(serverErrorText({ code: 'import_duplicate', params: { date: '2026-10-07' } })).toBe('This file was already imported on Oct 7, 2026.')
  })

  it('leaves unknown codes, missing values and other answers alone', () => {
    for (const params of [{}, null, 'x', { count: '' }, { count: 'many' }, { count: 50 }, { date: '' }, { date: '2026-13-45' }, { date: '2026-02-30' }, { date: 'today' }]) {
      expect(serverErrorText({ code: 'link_limit', params })).toBeUndefined()
      expect(serverErrorText({ code: 'import_duplicate', params })).toBeUndefined()
    }
    for (const body of [{ code: 'something_new', detail: 'x' }, { code: 'toString' }, { code: 'link_limit' }, { detail: 'x' }, 'x', null, undefined]) {
      expect(serverErrorText(body)).toBeUndefined()
    }
  })
})
