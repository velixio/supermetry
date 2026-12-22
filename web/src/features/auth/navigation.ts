export function safeAuthNext(next: string): string {
  if (!next.startsWith('/') || next.startsWith('//') || /[\\\t\r\n]/.test(next)) return '/'
  let parsed: URL
  try { parsed = new URL(next, window.location.origin) } catch { return '/' }
  if (parsed.origin !== window.location.origin) return '/'
  // Resolving the dots can leave two slashes at the start.
  if (parsed.pathname.startsWith('//')) return '/'
  return `${parsed.pathname}${parsed.search}${parsed.hash}`
}
