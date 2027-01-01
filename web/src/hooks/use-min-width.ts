import * as React from 'react'

/** Numeric minimums are pixels. Use rem to match Tailwind breakpoints. */
export function useMinWidth(minimum: number | `${number}rem`): boolean {
  const query = React.useMemo(() => {
    if (typeof window === 'undefined' || !window.matchMedia) return null
    const width = typeof minimum === 'number' ? `${minimum}px` : minimum
    return window.matchMedia(`(min-width: ${width})`)
  }, [minimum])

  const read = React.useCallback(() => {
    if (typeof window === 'undefined') return false
    if (typeof minimum === 'number') return window.innerWidth >= minimum
    // jsdom has no matchMedia. Assume the usual 16px default there.
    return query?.matches ?? window.innerWidth >= parseFloat(minimum) * 16
  }, [minimum, query])

  const [matches, setMatches] = React.useState(read)
  React.useEffect(() => {
    const onChange = () => setMatches(read())
    query?.addEventListener('change', onChange)
    onChange()
    return () => query?.removeEventListener('change', onChange)
  }, [query, read])

  return matches
}
