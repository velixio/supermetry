import { ChevronDownIcon, ChevronUpIcon } from 'lucide-react'
import { useCallback, useLayoutEffect, useRef, useState, type ReactNode } from 'react'

import { DropdownMenuGroup } from '@/components/ui/dropdown-menu'

type Edges = { above: boolean; below: boolean }

/**
 * The switcher's projects. They take the height that the screen leaves and scroll on their own; while more projects are
 * out of view, an arrow at that edge says so and scrolls one page further when clicked. The arrows are for the pointer
 * only: the keyboard moves through the items, which scroll into view by themselves.
 */
export function ScrollingProjects({ children }: { children: ReactNode }) {
  const ref = useRef<HTMLDivElement>(null)
  const [edges, setEdges] = useState<Edges>({ above: false, below: false })

  const measure = useCallback(() => {
    const list = ref.current
    if (!list) return
    // One pixel of slack: zoomed pages give fractional scroll positions.
    const above = list.scrollTop > 1
    const below = list.scrollTop + list.clientHeight < list.scrollHeight - 1
    setEdges((current) => (current.above === above && current.below === below ? current : { above, below }))
  }, [])

  useLayoutEffect(() => {
    const list = ref.current
    if (!list) return
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(list)
    for (const child of Array.from(list.children)) observer.observe(child)
    return () => observer.disconnect()
  }, [measure, children])

  const page = (direction: 1 | -1) => {
    const list = ref.current
    if (!list) return
    list.scrollBy({ top: direction * Math.max(list.clientHeight - 48, 32), behavior: 'smooth' })
  }

  return (
    <div className="relative flex min-h-24 flex-col">
      <DropdownMenuGroup ref={ref} onScroll={measure} className="min-h-0 overflow-y-auto overscroll-contain" data-testid="switcher-projects">
        {children}
      </DropdownMenuGroup>
      {edges.above ? <MoreArrow edge="top" onClick={() => page(-1)} /> : null}
      {edges.below ? <MoreArrow edge="bottom" onClick={() => page(1)} /> : null}
    </div>
  )
}

function MoreArrow({ edge, onClick }: { edge: 'top' | 'bottom'; onClick: () => void }) {
  const Icon = edge === 'top' ? ChevronUpIcon : ChevronDownIcon
  return (
    <div
      aria-hidden="true"
      data-testid={`switcher-more-${edge === 'top' ? 'above' : 'below'}`}
      className={`pointer-events-none absolute inset-x-0 flex h-7 justify-center from-popover via-popover/90 to-transparent ${edge === 'top' ? 'top-0 items-start bg-linear-to-b' : 'bottom-0 items-end bg-linear-to-t'}`}
    >
      <button
        type="button"
        tabIndex={-1}
        onClick={onClick}
        // Keep the menu's focus on its items.
        onPointerDown={(event) => event.preventDefault()}
        className="pointer-events-auto flex h-5 w-10 items-center justify-center rounded-full border bg-popover text-muted-foreground shadow-sm hover:bg-accent hover:text-foreground"
      >
        <Icon className="size-3.5" />
      </button>
    </div>
  )
}
