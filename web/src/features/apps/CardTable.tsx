import type { ComponentProps } from 'react'

import * as UI from '@/components/ui/table'
import { cn } from '@/lib/utils'

// Keep table semantics when the rows use grid layout on phones. The column headers
// still name each cell, so the repeated visible labels are for sighted readers only.
export function Table(props: ComponentProps<'table'>) {
  return <UI.Table role="table" className="max-sm:block" {...props} />
}

export function TableHeader(props: ComponentProps<'thead'>) {
  return <UI.TableHeader role="rowgroup" className="max-sm:block max-sm:[&>tr]:flex max-sm:[&>tr]:flex-wrap max-sm:[&>tr]:border-0 max-sm:[&>tr]:p-0" {...props} />
}

export function TableHead({ className, ...props }: ComponentProps<'th'>) {
  const mobile = props['aria-sort'] ? 'max-sm:h-auto max-sm:whitespace-normal max-sm:wrap-anywhere max-sm:[&>button]:min-h-10' : 'max-sm:sr-only'
  return <UI.TableHead role="columnheader" className={cn(className, mobile)} {...props} />
}

export function TableBody(props: ComponentProps<'tbody'>) {
  return <UI.TableBody role="rowgroup" className="max-sm:grid max-sm:grid-cols-1 max-sm:gap-3" {...props} />
}

export function TableRow({ className, ...props }: ComponentProps<'tr'>) {
  return <UI.TableRow role="row" className={cn('max-sm:grid max-sm:grid-cols-1 max-sm:items-center max-sm:gap-2 max-sm:rounded-lg max-sm:border max-sm:bg-card max-sm:p-3', className)} {...props} />
}

export function TableCell({ label, children, className, ...props }: ComponentProps<'td'> & { label?: string }) {
  return (
    <UI.TableCell role="cell" className={cn('max-sm:min-w-0 max-sm:max-w-full max-sm:p-0 max-sm:whitespace-normal max-sm:wrap-anywhere', label && 'max-sm:col-span-full max-sm:flex max-sm:flex-wrap max-sm:justify-between max-sm:gap-x-3 max-sm:text-end', className)} {...props}>
      {label ? (
        <>
          {/* Keep the label out of a copied value, especially a release name. */}
          <span aria-hidden="true" data-label={label} className="text-start text-muted-foreground before:content-[attr(data-label)] sm:hidden" />
          <span className="min-w-0 sm:contents">{children}</span>
        </>
      ) : children}
    </UI.TableCell>
  )
}
