import { expect, it, vi } from 'vitest'

import { preloadPage } from './preloadPage'

function router(pathname: string, load = vi.fn(async () => undefined as void)) {
  return {
    load,
    latestLocation: { pathname } as never,
    matchRoutes: () => [{ routeId: '__root__' }, { routeId: '/app' }] as never,
    routesById: { __root__: 'root', '/app': 'app' } as never,
    loadRouteChunk: load as never,
  }
}

it('loads the code of the opened page while the account is still loading', () => {
  const r = router('/app/acme')
  preloadPage(r, 'theme=dark; supermetry_csrf=abc')
  expect(r.load.mock.calls).toEqual([['root'], ['app']])
})

it.each([
  ['without a session', '/app', 'theme=dark'],
  ['with a cookie of a similar name', '/app', 'x_supermetry_csrf=abc'],
  ['outside the dashboard', '/login', 'supermetry_csrf=abc'],
  ['on a path that only starts alike', '/apple', 'supermetry_csrf=abc'],
])('loads nothing %s', (_name, path, cookie) => {
  const r = router(path)
  preloadPage(r, cookie)
  expect(r.load).not.toHaveBeenCalled()
})

it('leaves a failed load to the router', async () => {
  const load = vi.fn(async () => { throw new TypeError('Failed to fetch dynamically imported module') })
  preloadPage(router('/app', load as never), 'supermetry_csrf=abc')
  // An unhandled rejection would fail this run.
  await new Promise((resolve) => setTimeout(resolve))
  expect(load).toHaveBeenCalledTimes(2)
})
