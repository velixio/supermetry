export type AdminListSearch = { q?: string; sort?: string; order?: 'asc' | 'desc' }

/** The search of a list that can be sorted by these columns; the server refuses any other. */
export const adminSearch = (...sorts: string[]) => (value: Record<string, unknown>): AdminListSearch => ({
  // The words true and false come from the address as booleans.
  q: (typeof value.q === 'string' || typeof value.q === 'boolean') && String(value.q).trim() ? String(value.q).slice(0, 200) : undefined,
  sort: sorts.find((sort) => sort === value.sort),
  order: value.order === 'asc' || value.order === 'desc' ? value.order : undefined,
})
