import { useEffect, useRef, useState } from 'react'

type Pages = {
  error: Error | null
  isFetchingNextPage: boolean
  isFetchNextPageError: boolean
  fetchNextPage: () => Promise<{ error: Error | null; isFetchNextPageError: boolean }>
}

/**
 * For a "Load more" button below a list of `count` rows; `list` is the ref of the element whose children are the rows,
 * which need tabIndex={-1}. A loaded page moves the focus to its first row, because the button may be gone by then;
 * without new rows the last one takes it. After an error the focus stays on the button. `of` names what is listed, for
 * example the filters: a page that arrives after it changed moves nothing.
 *
 * Give the button aria-disabled while a page loads, not disabled, which drops the focus.
 */
export function useLoadMore<T extends HTMLElement>(pages: Pages, count: number, of = '') {
  const { isFetchingNextPage: loading, isFetchNextPageError: failed } = pages
  const list = useRef<T>(null)
  const [tried, setTried] = useState<{ index: number; of: string; error: Error | null } | null>(null)
  const handled = useRef(tried)
  useEffect(() => {
    if (tried === null || handled.current === tried) return
    handled.current = tried
    if (tried.error || tried.of !== of) return
    const row = list.current?.children[Math.min(tried.index, count - 1)] as HTMLElement | undefined
    row?.focus()
  }, [tried, count, of])
  const loadMore = async () => {
    if (loading) return
    const result = await pages.fetchNextPage()
    setTried({ index: count, of, error: result.isFetchNextPageError ? result.error : null })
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
