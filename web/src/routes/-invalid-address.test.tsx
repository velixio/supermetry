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

describe('text in the address', () => {
  const fields = [
    ['/app/admin/users', 'q'],
    ['/app/admin/organizations', 'q'],
    ['/app/admin/sites', 'q'],
    ['/app', 'q'],
    ['/app/acme/sites', 'q'],
    ['/app/acme/sites', 'org'],
    [`${site}/replays`, 'q'],
    [`${site}/obs/logs`, 'q'],
    [`${site}/profiles`, 'search'],
    [`${site}/events`, 'name'],
    [`${site}/events`, 'property'],
    [`${site}/issues`, 'q'],
    [`${site}/issues`, 'query'],
    [`${site}/issues`, 'release'],
    [`${site}/issues`, 'environment'],
    [`${site}/releases/compare`, 'a'],
    [`${site}/releases/compare`, 'b'],
    [`${site}/journeys`, 'path'],
    [`${site}/heatmaps`, 'path'],
    [`${site}/settings/integrations`, 'integration'],
    ['/login', 'next'],
    ['/setup', 'token'],
  ]
  it.each(fields)('%s gets the words of %s as text', (path, key) => {
    for (const word of ['true', 'false', '12', '1e3', 'null', 'anna']) expect(pageSearch(`${path}?${key}=${word}`)[key]).toBe(word)
  })
  // The pages of apps read their address again with parseAppSearch, so they are left out here.
  it.each(fields.filter(([path]) => !path.endsWith('/issues')))('%s gets no other kind of value for %s', (path, key) => {
    expect(['string', 'undefined']).toContain(typeof pageSearch(`${path}?${key}=${encodeURIComponent('{"a":1}')}`)[key])
  })
})
