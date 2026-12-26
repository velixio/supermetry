type ReplayNode = {
  attributes?: Record<string, unknown>
  childNodes?: ReplayNode[]
}

/** How long the recording waits for its style sheets after the last one that has arrived. */
export const styleSheetWait = 5_000

/**
 * Puts the style sheets back into the recording. One that cannot be fetched, or not in time,
 * only loses its styling: it must not keep the replay from playing. `complete` is false then.
 */
export async function rehydrateCSS<T>(
  events: T,
  fetchCSS: (hash: string) => Promise<string>,
): Promise<{ events: T; complete: boolean }> {
  const nodes: ReplayNode[] = []
  collectNodes(events, nodes)
  const missing = new Map<string, Record<string, unknown>[]>()
  for (const { attributes } of nodes) {
    const hash = attributes?._cssRef
    if (!attributes || typeof hash !== 'string') continue
    delete attributes._cssRef
    missing.set(hash, [...(missing.get(hash) ?? []), attributes])
  }
  if (missing.size === 0) return { events, complete: true }

  await new Promise<void>((resolve) => {
    let over = false
    let timer: ReturnType<typeof setTimeout> | undefined
    const end = () => {
      over = true
      clearTimeout(timer)
      resolve()
    }
    const wait = () => {
      clearTimeout(timer)
      timer = setTimeout(end, styleSheetWait)
    }
    wait()
    void Promise.all([...missing].map(async ([hash, places]) => {
      const text = await fetchCSS(hash).catch(() => undefined)
      if (over || text === undefined) return
      for (const attributes of places) attributes._cssText = text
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
