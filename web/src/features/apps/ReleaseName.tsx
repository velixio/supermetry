import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { appsCore } from '@/messages/appsCore'

/** Longer names, such as a package with a version and a commit, are cut in tables. */
const SHOWN = 28

/** A release name in a table. A long one is cut, and a button shows all of it by mouse, keyboard and touch. */
export function ReleaseName({ name }: { name: string }) {
  if (name.length <= SHOWN) return <bdi>{name}</bdi>
  return (
    <Popover>
      <PopoverTrigger asChild>
        <button type="button" dir="ltr" className="inline-block min-h-6 max-w-44 truncate rounded-sm align-middle underline decoration-dotted underline-offset-2 outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50">{name}</button>
      </PopoverTrigger>
      <PopoverContent align="start" aria-label={appsCore.filters.release} className="w-auto max-w-[min(24rem,calc(100vw-2rem))] text-sm wrap-anywhere" dir="ltr">{name}</PopoverContent>
    </Popover>
  )
}
