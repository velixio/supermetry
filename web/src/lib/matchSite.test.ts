import { expect, it } from 'vitest'

import { resolveSite } from './matchSite'

it('checks the whole list for a slug before falling back to public and numeric IDs', () => {
  const alpha = { id: 1, name: 'Alpha', slug: 'alpha', public_id: 'alpha-public' }
  const zulu = { id: 2, name: 'Zulu', slug: '1', public_id: 'zulu-public' }
  for (const sites of [[alpha, zulu], [zulu, alpha]]) {
    expect(resolveSite(sites, '1')).toBe(zulu)
    expect(resolveSite(sites, 'alpha-public')).toBe(alpha)
    expect(resolveSite(sites, '2')).toBe(zulu)
    expect(resolveSite(sites, 'missing')).toBeUndefined()
  }
  expect(resolveSite([{ id: 3, name: 'Legacy' }], undefined)).toBeUndefined()
})
