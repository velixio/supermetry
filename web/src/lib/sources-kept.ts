import { createContext, useContext } from 'react'

import type { Site } from '@/lib/me'

type SourceSite = Pick<Site, 'is_demo' | 'kind' | 'tracking_policy'>

/**
 * Whether the project records where visits came from. The server leaves it out with profiles off and in
 * anonymous mode (internal/writer/tracking.go), and app projects have none. An empty source then does not
 * mean a direct visit.
 */
export function sourcesKept(site: SourceSite | undefined): boolean {
  if (!site) return true
  if (site.kind === 'app') return false
  return site.is_demo === true || site.tracking_policy?.effective_mode === 'identified'
}

export const SourcesKeptContext = createContext(true)

export function useSourcesKept(): boolean {
  return useContext(SourcesKeptContext)
}
