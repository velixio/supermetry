import { useLayoutEffect, useRef, useState, type RefObject } from 'react'

import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { appsCore } from '@/messages/appsCore'

/** Shorter names always fit. */
const SHORT = 16
/** What stays of the end of a cut name: two builds of one version often differ only there. */
const END = 5

/**
 * A release name, such as `package@version+commit`, for a flex box of limited width. Without room the package is cut
 * first and the text before the end next, so that the version and the end stay visible. The box needs the name as its label.
 */
export function CutName({ name }: { name: string }) {
  if (name.length <= SHORT) return <span>{name}</span>
  const at = Math.max(name.lastIndexOf('@'), 0)
  const end = Math.max(name.length - END, at)
  return (
    <>
      {at > 0 ? <span className="shrink-[9999] truncate" style={{ minWidth: `${Math.min(at, 5)}ch` }}>{name.slice(0, at)}</span> : null}
      <span className="min-w-0 truncate">{name.slice(at, end)}</span>
      <span className="shrink-0">{name.slice(end)}</span>
    </>
  )
}

/** Whether a part of the name in the box is cut, at its present width and text size. */
function useCut(box: RefObject<HTMLElement | null>, name: string): boolean {
  const [cut, setCut] = useState(false)
  useLayoutEffect(() => {
    const element = box.current
    if (!element) return
    const measure = () => setCut([...element.children].some((part) => part.scrollWidth > part.clientWidth))
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const sizes = new ResizeObserver(measure)
    for (const part of element.children) sizes.observe(part)
    return () => sizes.disconnect()
    // `cut` too: the name then moves into a button or out of it, as a new element.
  }, [box, name, cut])
  return cut
}

/** A release name in a table. If it is cut, a button shows all of it by mouse, keyboard and touch. */
export function ReleaseName({ name }: { name: string }) {
  const box = useRef<HTMLSpanElement>(null)
  const cut = useCut(box, name)
  const text = <span ref={box} dir="ltr" className="inline-flex max-w-44 align-middle"><CutName name={name} /></span>
  if (!cut) return text
  return (
    <Popover>
      <PopoverTrigger asChild>
        <button type="button" aria-label={name} className="inline-flex min-h-6 items-center rounded-sm align-middle underline decoration-dotted underline-offset-2 outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50">{text}</button>
      </PopoverTrigger>
      <PopoverContent align="start" aria-label={appsCore.filters.release} className="w-auto max-w-[min(24rem,calc(100vw-2rem))] text-sm wrap-anywhere" dir="ltr">{name}</PopoverContent>
    </Popover>
  )
}
