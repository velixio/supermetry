import { afterEach, describe, expect, it } from 'vitest'

import { switchLocale } from '@/lib/i18n'

import { filterText, removeFilterText } from './filterText'

describe('filterText', () => {
  afterEach(() => switchLocale('en'))

  it('uses the words of the filter dialog', () => {
    expect(filterText({ dimension: 'utm_source', operator: 'is_not', values: ['google'] })).toBe('UTM source is not google')
    expect(filterText({ dimension: 'country', operator: 'is', values: ['DE', 'FR'] })).toBe('Country is Germany, France')
    expect(filterText({ dimension: 'city', operator: 'is', values: ['Springfield', 'US'] })).toBe('City is Springfield, United States')
    expect(filterText({ dimension: 'device', operator: 'is', values: ['mobile'] })).toBe('Device is Mobile')
    expect(filterText({ dimension: 'prop:plan', operator: 'starts_with', values: ['p'] })).toBe('plan starts with p')
    expect(filterText({ dimension: 'entry', operator: 'contains', values: ['/blog'] })).toBe('Entry page contains /blog')
  })

  it('names every dimension that a link can filter by', () => {
    for (const dimension of ['browser', 'browser_version', 'channel', 'city', 'country', 'device', 'entry', 'event', 'exit', 'goal', 'hostname', 'language', 'revenue_currency', 'os', 'os_version', 'page', 'path', 'region', 'source', 'screen_size', 'utm_campaign', 'utm_content', 'utm_medium', 'utm_source', 'utm_term']) {
      expect(filterText({ dimension, operator: 'is', values: ['x'] })).not.toContain(dimension.includes('_') ? dimension : `${dimension} is`)
    }
  })

  it('is translated, and the spoken label holds the visible text', async () => {
    await switchLocale('ar')
    const filter = { dimension: 'device', operator: 'is' as const, values: ['mobile'] }
    expect(filterText(filter)).not.toMatch(/[a-z]/i)
    expect(removeFilterText(filter)).toContain(filterText(filter))
    await switchLocale('hi')
    expect(removeFilterText(filter)).toContain(filterText(filter))
  })
})
