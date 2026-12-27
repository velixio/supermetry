import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { useEffect, useState, type FormEvent, type ReactNode } from 'react'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import type { AdminSort, AdminSystem } from './adminApi'
import { mainAdmin } from '@/messages/mainAdmin'
import { activeLocale } from '@/lib/i18n/intl'

export function versionCheckNotice(update: AdminSystem['update']) {
  if (!update.current_version || update.current_version === 'dev') return mainAdmin.buildNotComparable
  if (update.check_error || !update.latest_version || !update.checked_at) return mainAdmin.updateUnknown
  return null
}

export function AdminPage({ title, description, children }: { title: string; description?: string; children: ReactNode }) {
  return (
    <PageContainer width="narrow">
      <section className="flex min-w-0 flex-col gap-4" aria-labelledby="admin-page-title">
        <PageHeader titleId="admin-page-title" title={title} description={description} />
        {children}
      </section>
    </PageContainer>
  )
}

/** The search box of the admin lists. `initial` comes from the URL (?q=) so results can be linked and survive Back. */
export function SearchForm({ onSearch, initial = '' }: { onSearch: (value: string) => void; initial?: string }) {
  const [value, setValue] = useState(initial)
  useEffect(() => setValue(initial), [initial])
  const submit = (event: FormEvent) => {
    event.preventDefault()
    onSearch(value)
  }
  return (
    <form role="search" className="flex flex-wrap items-end gap-2" onSubmit={submit}>
      <label className="flex min-w-0 flex-1 flex-col gap-1 text-sm font-medium sm:max-w-sm">
        {mainAdmin.searchLabel}
        <Input type="search" maxLength={200} value={value} placeholder={mainAdmin.searchPlaceholder} onChange={(event) => setValue(event.target.value)} />
      </label>
      <Button type="submit" variant="outline" className="max-sm:min-h-11">{mainAdmin.searchLabel}</Button>
    </form>
  )
}

export function ErrorLine({ error }: { error: unknown }) {
  if (!error) return null
  return <p role="alert" className="text-sm text-destructive">{error instanceof Error ? error.message : String(error)}</p>
}

export function formatDate(value?: string | null, empty: string = mainAdmin.neverSignedIn) {
  if (!value) return empty
  return new Date(value).toLocaleString(activeLocale(), { dateStyle: 'medium', timeStyle: 'short' })
}

/** Search state for an admin list: the URL's ?q= when the route provides it, local state otherwise. */
export function useAdminSearch(search?: string, onSearch?: (value: string) => void): [string, (value: string) => void] {
  const [local, setLocal] = useState('')
  return search !== undefined && onSearch ? [search, onSearch] : [local, setLocal]
}

/** Sort state of an admin list: the URL's ?sort=&order= when the route provides it, local state otherwise. */
export function useAdminSort(sort?: AdminSort, onSort?: (sort: AdminSort) => void): [AdminSort, (next: AdminSort) => void] {
  const [local, setLocal] = useState<AdminSort>({})
  return onSort ? [sort ?? {}, onSort] : [local, setLocal]
}

/** A table header that sorts the list on the server; `field` is the API sort key. */
export function SortHeader({ field, label, sort, onSort }: { field: string; label: ReactNode; sort: AdminSort; onSort: (sort: AdminSort) => void }) {
  const active = sort.sort === field
  const order = active ? sort.order ?? 'asc' : undefined
  return (
    <th scope="col" className={cellClass} aria-sort={order === 'asc' ? 'ascending' : order === 'desc' ? 'descending' : undefined}>
      <button type="button" className="inline-flex items-center gap-1 uppercase max-sm:min-h-11" onClick={() => onSort({ sort: field, order: active && order === 'asc' ? 'desc' : 'asc' })}>
        {label}<span aria-hidden="true">{order === 'asc' ? '\u2191' : order === 'desc' ? '\u2193' : ''}</span>
      </button>
    </th>
  )
}

/** "Load more" under a cursor-paged list, with the error of the last try; `loadMore` and `error` come from useLoadMore. */
export function LoadMore({ query, loadMore, error }: { query: { hasNextPage: boolean; isFetchingNextPage: boolean }; loadMore: () => Promise<void>; error: Error | null }) {
  if (!query.hasNextPage) return null
  return (
    <div className="flex flex-col gap-2">
      <ErrorLine error={error} />
      <Button type="button" variant="outline" className="self-start max-sm:min-h-11" aria-disabled={query.isFetchingNextPage} onClick={() => void loadMore()}>{query.isFetchingNextPage ? mainAdmin.loading : mainAdmin.loadMore}</Button>
    </div>
  )
}

export const tableClass = 'w-full min-w-[40rem] text-start text-sm'
export const cellClass = 'px-3 py-2 align-top'
/** For a row with tabIndex={-1}, which takes the focus after "Load more". An outline, as table rows do not always show a ring. */
export const rowFocusClass = 'outline-none focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid'
