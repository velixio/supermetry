import { createMemoryHistory, createRouter } from '@tanstack/react-router'
import { describe, expect, it } from 'vitest'

import { parseSearch, stringifySearch } from '@/router'
import { routeTree } from '@/routeTree.gen'

/** The search values that the page at this address gets. */
function pageSearch(address: string): Record<string, unknown> {
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [address] }), parseSearch, stringifySearch })
  return router.matchRoutes(router.latestLocation).at(-1)!.search
}

const site = '/app/acme/site'

describe('a value in the address that is not one of the choices', () => {
  // The router merges what a page returns for the address with the address itself, so a value that is only left out comes back.
  it.each([
    [site, 'granularity', 'day'],
    [site, 'dash', 'builtin'],
    [site, 'from', '2026-01-31'],
    [site, 'to', '2026-01-31'],
    [site, 'period', '7d'],
    [site, 'compare', 'previous_year'],
    [site, 'metric', 'visits'],
    [`${site}/revenue`, 'granularity', 'day'],
    [`${site}/goals`, 'granularity', 'day'],
    [`${site}/retention`, 'interval', 'week'],
    [`${site}/heatmaps`, 'device', 'mobile'],
    [`${site}/journeys`, 'direction', 'end'],
    [`${site}/replays`, 'layout', 'cards'],
    [`${site}/replays`, 'has_events', 'true'],
    [`${site}/replays`, 'saved', 'true'],
    [`${site}/replays`, 'min_duration', '60'],
    [`${site}/replays`, 'max_duration', '60'],
    [`${site}/feedback`, 'show', 'linked'],
    [`${site}/settings/notification-history`, 'status', 'failed'],
    [`${site}/settings/notification-history`, 'channel', 'email'],
    ['/app', 'period', '7d'],
    ['/app/acme/sites', 'sort', 'name'],
    ['/app/acme/settings/api-keys', 'create', '1'],
    ['/app/acme/settings/invites', 'invite', '1'],
    ['/app/admin/users', 'order', 'desc'],
    ['/app/admin/users', 'sort', 'email'],
    ['/app/admin/organizations', 'sort', 'members'],
    ['/app/admin/sites', 'sort', 'storage'],
    ['/app/account/security', 'sso', 'connected'],
    ['/login', 'notice', 'reset'],
    ['/reset/token', 'setup', '1'],
  ])('%s does not get %s', (path, key, valid) => {
    expect(pageSearch(`${path}?${key}=junk`)[key]).not.toBe('junk')
    expect(String(pageSearch(`${path}?${key}=${valid}`)[key])).toBe(valid === '1' && key === 'setup' ? 'true' : valid)
  })
})

it.each(['true', 'false', '12', '1e3', 'null', 'anna'])('the administration lists search for %s as text', (word) => {
  for (const list of ['users', 'organizations', 'sites']) expect(pageSearch(`/app/admin/${list}?q=${word}`).q).toBe(word)
})
