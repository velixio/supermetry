let created: number | undefined

/** Remembers the project that was created just now, for the page that opens next. */
export function markCreated(siteId: number): void {
  created = siteId
}

/** True once for the project that was created just now. */
export function takeCreated(siteId: number): boolean {
  const match = created === siteId
  created = undefined
  return match
}
