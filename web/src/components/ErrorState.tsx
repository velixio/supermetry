import { useLayoutEffect, useRef } from 'react'
import { HistoryIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { keepFocusInCard } from '@/lib/returnFocus'
import { shell } from '@/messages/shell'

type ErrorStateProps = {
  detail?: string
  /** The failure itself, where a report can be refused because its details are no longer kept. */
  error?: unknown
  onRetry?: () => void
  /** Page-level failures interrupt (alert); panel failures are announced politely so several do not compete. */
  level?: 'panel' | 'page'
}

/** True when the server has no details for the range any more, and says from which day on it has them. */
export function detailsGone(error: unknown): boolean {
  return Boolean(error && typeof error === 'object' && 'available_from' in error && error.available_from)
}

/** Says so. It is no failure, and trying again gives the same answer. */
export function DetailsGone({ detail }: { detail?: string }) {
  return (
    <div className="flex min-h-36 items-center gap-3 px-4 py-6 text-sm text-muted-foreground" role="status">
      <HistoryIcon aria-hidden="true" className="size-4 shrink-0" />
      <p className="max-w-prose">{detail}</p>
    </div>
  )
}

export function ErrorState({ detail, error, onRetry, level = 'panel' }: ErrorStateProps) {
  // When trying again works, the button goes with this box: the focus then goes to the heading of the card, or to the title of the page.
  const box = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const element = box.current
    return () => { if (element?.contains(document.activeElement)) keepFocusInCard(element) }
  }, [])
  if (detailsGone(error)) return <DetailsGone detail={detail} />
  return (
    <div ref={box} className="flex min-h-36 flex-col items-start justify-center gap-3 px-4 py-6" role={level === 'page' ? 'alert' : 'status'}>
      <p className="text-sm text-muted-foreground">{detail ?? shell.errorState.fallback}</p>
      {onRetry ? <Button type="button" size="sm" variant="outline" onClick={onRetry}>{shell.errorState.retry}</Button> : null}
    </div>
  )
}
