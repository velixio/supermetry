export function safeAuthNext(next: string): string {
  if (!next.startsWith('/') || next.startsWith('//') || /[\\\t\r\n]/.test(next)) return '/'
  let parsed: URL
  try { parsed = new URL(next, window.location.origin) } catch { return '/' }
  if (parsed.origin !== window.location.origin) return '/'
  // Resolving the dots can leave two slashes at the start.
  if (parsed.pathname.startsWith('//')) return '/'
  if (opensProvider(parsed.pathname)) return '/'
  return `${parsed.pathname}${parsed.search}${parsed.hash}`
}

/**
 * Paths that go on to the sign-in provider. A link must not lead there without a click, however its
 * path is written, so this looks at the plainest form of it.
 */
function opensProvider(pathname: string): boolean {
  let path = pathname
  for (let previous = ''; path !== previous;) {
    previous = path
    path = path.replace(/%([0-9a-f]{2})/gi, (_, hex: string) => String.fromCharCode(parseInt(hex, 16)))
  }
  path = new URL(path.replace(/[\\/]+/g, '/').replace(/[?#]/g, '_'), window.location.origin).pathname
  return /^\/api\/private\/auth\/oidc(\/|$)/i.test(path)
}
