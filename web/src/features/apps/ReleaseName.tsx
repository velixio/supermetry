import { useLayoutEffect, useRef, useState, type ReactNode } from 'react'

import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { cn } from '@/lib/utils'
import { appsCore } from '@/messages/appsCore'

/** What stays of the end of a cut name: two builds of one version often differ only there. */
const END = 5

/** One observer for all names and their available widths. */
const measures = new WeakMap<Element, () => void>()
let sizes: ResizeObserver | undefined

/** Whether the name is longer than its box, which has the same width either way. */
function useCut(name: string) {
  const full = useRef<HTMLSpanElement>(null)
  const [cut, setCut] = useState(false)
  useLayoutEffect(() => {
    const element = full.current
    const box = element?.parentElement
    if (!element || !box) return
    const measure = () => setCut(element.scrollWidth > box.clientWidth)
    measure()
    if (typeof ResizeObserver === 'undefined') return
    sizes ??= new ResizeObserver((entries) => entries.forEach((entry) => measures.get(entry.target)?.()))
    const targets = [element, box]
    for (const target of targets) {
      measures.set(target, measure)
      sizes.observe(target)
    }
    return () => {
      for (const target of targets) {
        measures.delete(target)
        sizes?.unobserve(target)
      }
    }
    // `cut` too: a button around the name makes it a new element.
  }, [name, cut])
  return { full, cut }
}

/** Drawn by CSS, so that it is not copied or found a second time. */
const piece = 'overflow-hidden text-ellipsis whitespace-pre before:content-[attr(data-text)]'

/** What shows of a cut name: the package is cut first and the text before the end next, so the version and the end stay. */
function Pieces({ name }: { name: string }) {
  const at = Math.max(name.lastIndexOf('@'), 0)
  const end = Math.max(name.length - END, at)
  return (
    <span aria-hidden="true" className="absolute inset-0 flex max-sm:justify-end [text-decoration:inherit]">
      {at > 0 ? <span className={cn(piece, at > END ? 'min-w-[5ch] shrink-[9999]' : 'shrink-0')} data-text={name.slice(0, at)} /> : null}
      <span className={cn(piece, 'min-w-0')} data-text={name.slice(at, end)} />
      <span className={cn(piece, 'shrink-0')} data-text={name.slice(end)} />
    </span>
  )
}

/**
 * A release name, such as `package@version+commit`, in a box of limited width. The whole name is always there as one text
 * for copying, search and screen readers. If it is cut, that text is transparent and the pieces are drawn over it (`cut-text` in index.css).
 */
export function CutName({ name, className, around = (text) => text }: { name: string; className?: string; around?: (text: ReactNode, cut: boolean) => ReactNode }) {
  const { full, cut } = useCut(name)
  return around(
    <span dir="ltr" className={cn('relative inline-block max-w-44 [text-decoration:inherit] overflow-clip align-middle whitespace-pre select-text', className)}>
      <span ref={full} className={cn('inline-block align-top [text-decoration:inherit]', cut && 'cut-text')}>{name}</span>
      {cut ? <Pieces name={name} /> : null}
    </span>, cut)
}

/** A release name in a table. If it is cut, a button shows all of it by mouse, keyboard and touch. */
export function ReleaseName({ name }: { name: string }) {
  return <CutName name={name} className="min-w-0 max-sm:max-w-[min(11rem,100%)]" around={(text, cut) => cut ? (
    <Popover>
      <PopoverTrigger asChild>
        <button type="button" className="inline-flex min-h-6 max-sm:max-w-[min(11rem,100%)] items-center rounded-sm align-middle underline decoration-dotted underline-offset-2 outline-none select-text focus-visible:ring-[3px] focus-visible:ring-ring/50">{text}</button>
      </PopoverTrigger>
      <PopoverContent align="start" aria-label={appsCore.filters.release} className="w-auto max-w-[min(24rem,calc(100vw-2rem))] text-sm wrap-anywhere" dir="ltr">{name}</PopoverContent>
    </Popover>
  ) : text} />
}
