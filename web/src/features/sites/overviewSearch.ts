import { searchString } from '@/lib/search'

export type SitesOverviewSort = 'name' | 'visitors' | 'change' | 'created' | 'last_event'
export type SitesOverviewView = 'cards' | 'table'

export type SitesOverviewSearch = {
  q?: string
  org?: string
  period?: '24h' | '7d' | '30d'
  sort?: SitesOverviewSort
}

const periods = new Set(['24h', '7d', '30d'])
const sorts = new Set<SitesOverviewSort>(['name', 'visitors', 'change', 'created', 'last_event'])

export function parseSitesOverviewSearch(value: unknown): SitesOverviewSearch {
  const search = value && typeof value === 'object' ? value as Record<string, unknown> : {}
  return {
    q: searchString(search.q).slice(0, 120) || undefined,
    org: searchString(search.org).slice(0, 120) || undefined,
    period: typeof search.period === 'string' && periods.has(search.period) ? search.period as SitesOverviewSearch['period'] : undefined,
    sort: typeof search.sort === 'string' && sorts.has(search.sort as SitesOverviewSort) ? search.sort as SitesOverviewSort : undefined,
  }
}
