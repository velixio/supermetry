import type { AnyRouter } from '@tanstack/react-router'

/**
 * Requests the code of the page being opened before the account has loaded; the router itself asks for it only
 * after that. Only with a session cookie, so a visitor who is about to be sent to the sign-in page does not load
 * the dashboard first. A failed request is no error here: the router requests the page again and handles it.
 */
export function preloadPage(router: Pick<AnyRouter, 'latestLocation' | 'matchRoutes' | 'loadRouteChunk' | 'routesById'>, cookie = document.cookie): void {
  if (!/^\/app(\/|$)/.test(router.latestLocation.pathname) || !/(?:^|;\s*)supermetry_csrf=/.test(cookie)) return
  for (const match of router.matchRoutes(router.latestLocation)) {
    void router.loadRouteChunk(router.routesById[match.routeId])?.catch(() => undefined)
  }
}
