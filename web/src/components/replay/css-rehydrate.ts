type ReplayNode = {
  attributes?: Record<string, unknown>
  childNodes?: ReplayNode[]
}

/** How long the recording waits for its style sheets after the last piece of one that has arrived. */
export const styleSheetWait = 5_000
/** How long it waits for them in all, however steadily they come. */
export const styleSheetLimit = 60_000

/** Loads one style sheet. It calls `arrived` for every piece of it, and ends with the signal. */
export type FetchCSS = (hash: string, signal: AbortSignal, arrived: () => void) => Promise<string>

/**
 * Puts the style sheets back into the recording. One that cannot be fetched, or not in time,
 * only loses its styling: it must not keep the replay from playing. `complete` is false then,
 * and `sheets` has those that did arrive, for the next try. No download goes on after the end.
 */
export async function rehydrateCSS<T>(
  events: T,
  fetchCSS: FetchCSS,
  { signal, sheets = new Map() }: { signal?: AbortSignal; sheets?: Map<string, string> } = {},
): Promise<{ events: T; complete: boolean }> {
  const nodes: ReplayNode[] = []
  collectNodes(events, nodes)
  const missing = new Map<string, Record<string, unknown>[]>()
  for (const { attributes } of nodes) {
    const hash = attributes?._cssRef
    if (!attributes || typeof hash !== 'string') continue
    delete attributes._cssRef
    const known = sheets.get(hash)
    if (known !== undefined) attributes._cssText = known
    else missing.set(hash, [...(missing.get(hash) ?? []), attributes])
  }
  if (missing.size === 0) return { events, complete: true }

  const downloads = new AbortController()
  await new Promise<void>((resolve) => {
    let timer: ReturnType<typeof setTimeout> | undefined
    const end = () => {
      clearTimeout(timer)
      clearTimeout(limit)
      signal?.removeEventListener('abort', end)
      downloads.abort()
      resolve()
    }
    const wait = () => {
      if (downloads.signal.aborted) return
      clearTimeout(timer)
      timer = setTimeout(end, styleSheetWait)
    }
    const limit = setTimeout(end, styleSheetLimit)
    if (signal?.aborted) return end()
    signal?.addEventListener('abort', end)
    wait()
    void Promise.all([...missing].map(async ([hash, places]) => {
      const text = await fetchCSS(hash, downloads.signal, wait).catch(() => undefined)
      if (downloads.signal.aborted || text === undefined) return
      for (const attributes of places) attributes._cssText = text
      sheets.set(hash, text)
      missing.delete(hash)
      wait()
    })).then(end)
  })
  return { events, complete: missing.size === 0 }
}

function collectNodes(value: unknown, nodes: ReplayNode[]) {
  if (!value || typeof value !== 'object') return
  if (Array.isArray(value)) {
    for (const item of value) collectNodes(item, nodes)
    return
  }
  const object = value as Record<string, unknown>
  if (object.attributes && typeof object.attributes === 'object') {
    nodes.push(object as ReplayNode)
  }
  for (const child of Object.values(object)) collectNodes(child, nodes)
}
