// An explicit URL order wins. Store only the allow-listed ordering, never filters or search text.
export function readOrder(key: string): string | undefined {
  try { return localStorage.getItem('supermetry.order.' + key) ?? undefined } catch { return undefined }
}

export function rememberOrder(key: string, order: string) {
  try { localStorage.setItem('supermetry.order.' + key, order) } catch { /* Storage may be disabled. */ }
}
