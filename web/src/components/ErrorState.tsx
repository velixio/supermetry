import { useLayoutEffect, useRef } from 'react'

import { Button } from '@/components/ui/button'
import { keepFocusInCard } from '@/lib/returnFocus'
import { shell } from '@/messages/shell'

type ErrorStateProps = {
  detail?: string
  onRetry?: () => void
  /** Page-level failures interrupt (alert); panel failures are announced politely so several do not compete. */
  level?: 'panel' | 'page'
}

export function ErrorState({ detail, onRetry, level = 'panel' }: ErrorStateProps) {
  // When trying again works, the button goes with this box: the focus then goes to the heading of the card, or to the title of the page.
  const box = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const element = box.current
    return () => { if (element?.contains(document.activeElement)) keepFocusInCard(element) }
  }, [])
  return (
    <div ref={box} className="flex min-h-36 flex-col items-start justify-center gap-3 px-4 py-6" role={level === 'page' ? 'alert' : 'status'}>
      <p className="text-sm text-muted-foreground">{detail ?? shell.errorState.fallback}</p>
      {onRetry ? <Button type="button" size="sm" variant="outline" onClick={onRetry}>{shell.errorState.retry}</Button> : null}
    </div>
  )
}
