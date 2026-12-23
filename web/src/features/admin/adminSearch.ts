export type AdminListSearch = { q?: string; sort?: string; order?: 'asc' | 'desc' }

export function parseAdminSearch(value: Record<string, unknown>): AdminListSearch {
  const out: AdminListSearch = {}
  if (typeof value.q === 'string' && value.q.trim()) out.q = value.q.slice(0, 200)
  if (typeof value.sort === 'string' && /^[a-z_]{1,20}$/.test(value.sort)) out.sort = value.sort
  if (value.order === 'asc' || value.order === 'desc') out.order = value.order
  return out
}
