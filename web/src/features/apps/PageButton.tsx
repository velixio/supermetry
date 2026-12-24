import { Button } from '@/components/ui/button'

/**
 * A paging button that keeps the keyboard focus when it has nowhere to go: a disabled button would lose it to the
 * page, and the reader would start again from the top.
 */
export function PageButton({ off, onClick, children }: { off: boolean; onClick: () => void; children: string }) {
  return <Button type="button" size="sm" variant="outline" aria-disabled={off} onClick={() => { if (!off) onClick() }}>{children}</Button>
}
