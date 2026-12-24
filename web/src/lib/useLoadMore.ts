import { useEffect, useRef, useState } from 'react'

import { focusPageTitle } from '@/lib/returnFocus'

type Pages = {
  error: Error | null
  hasNextPage: boolean
  isFetchingNextPage: boolean
  isFetchNextPageError: boolean
  fetchNextPage: () => Promise<{ error: Error | null; isFetchNextPageError: boolean }>
}

/**
 * Whether the focus may move to the new rows of `list`: it is still where it was at the press, usually on the button, or
 * it was lost with the button. While the button is there, a focus elsewhere means that the person moved on. A dialog
 * around the list takes a lost focus itself; any other dialog, such as the details of a row, was opened meanwhile.
 */
export function focusIsFree(atPress: Element | null, list: Element | null): boolean {
  const active = document.activeElement
  if (active === atPress) return true
  if (atPress?.isConnected) return false
  return !active || active === document.body
    || (active.matches('[role=dialog],[role=alertdialog]') && list !== null && active.contains(list))
}

/**
 * For a "Load more" button below a list of `count` rows; `list` is the ref of the element whose direct children are the
 * rows, which need tabIndex={-1}. A loaded page moves the focus to its first row, because the button may be gone by then;
 * if nothing more came and the button is gone, the last row takes it, and without any row the title of the page. The focus
 * stays on the button after an error or when a refresh replaced the load, and wherever the person has moved it meanwhile.
 *
 * `of` names everything that changes what is listed, for example the filters: a page that arrives after it changed moves
 * nothing. Give the button aria-disabled while a page loads, not disabled, which drops the focus.
 */
export function useLoadMore<T extends HTMLElement>(pages: Pages, count: number, of: string) {
  const { hasNextPage, isFetchingNextPage: loading, isFetchNextPageError: failed } = pages
  const list = useRef<T>(null)
  const [tried, setTried] = useState<{ index: number; of: string; atPress: Element | null; ok: boolean; error: Error | null } | null>(null)
  const handled = useRef(tried)
  useEffect(() => {
    if (tried === null || handled.current === tried) return
    handled.current = tried
    if (!tried.ok || tried.of !== of || !focusIsFree(tried.atPress, list.current)) return
    if (count <= tried.index && hasNextPage) return
    const row = list.current?.children[Math.min(tried.index, count - 1)] as HTMLElement | undefined
    if (row) row.focus()
    else focusPageTitle()
  }, [tried, count, of, hasNextPage])
  const loadMore = async () => {
    if (loading) return
    const atPress = document.activeElement
    const result = await pages.fetchNextPage()
    setTried({ index: count, of, atPress, ok: !result.error, error: result.isFetchNextPageError ? result.error : null })
  }
  // A refresh in the background keeps the error, but no longer says that it is one of the next page.
  const ofNextPage = failed || (pages.error !== null && pages.error === tried?.error)
  return {
    list,
    loadMore,
    /** Error of the last try to load more, for a message next to the button. Null while a new try runs. */
    loadMoreError: ofNextPage && !loading ? pages.error : null,
    /** Any other error of the list. */
    listError: ofNextPage ? null : pages.error,
  }
}
