import { describe, expect, it } from 'vitest'

import { withoutSearchQuery, withoutUserSearch } from './userSearch'

describe('addresses with an issue search', () => {
  it('drops a search that names a user and keeps the rest of the address', () => {
    for (const query of ['user:4821', '!user:4821', 'user.id:4821', 'is:unresolved !USER.ID:"48 21"']) {
      expect(withoutUserSearch(`/app/a/b/issues?period=7d&query=${encodeURIComponent(query)}&status=open#top`)).toBe('/app/a/b/issues?period=7d&status=open#top')
    }
    expect(withoutUserSearch('/app/a/b/issues?%71uery=user%3A4821')).toBe('/app/a/b/issues')
    expect(withoutUserSearch('/i?query=level%3Afatal&query=user%3A4821')).toBe('/i')
  })

  it('leaves other addresses exactly as they are', () => {
    for (const href of ['/app', '/app/a/b?period=7d', '/app/a/b/issues?query=release%3A1.4%20!level%3Ainfo&release=%221.4%22', '/x#a?query=user:1']) expect(withoutUserSearch(href)).toBe(href)
  })

  it('drops every search for storage', () => {
    expect(withoutSearchQuery('/app/a/b/issues?query=level%3Afatal&period=7d')).toBe('/app/a/b/issues?period=7d')
    expect(withoutSearchQuery('/app/a/b/issues?q=save')).toBe('/app/a/b/issues?q=save')
  })
})
