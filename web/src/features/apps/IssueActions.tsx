import { useEffect, useRef, type KeyboardEvent, type MouseEvent } from 'react'

import { Button } from '@/components/ui/button'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import type { AppIssueDetailData, StatusChange } from './api'

/**
 * For a browser that does not count the taps of a finger. It compares the times of the input, not of the page's work,
 * so a page that hangs or a slow server does not matter.
 */
const DOUBLE_CLICK_MS = 500

type Settled = { onSettled: () => void }

/**
 * Status and archive buttons. A change shows at once, so the opposite button takes the place of the pressed one:
 * the second click of a double click, or a held Enter key, must not undo the change, and the focus moves along.
 */
export function IssueActions({ status, onStatus, onArchive }: {
  status: AppIssueDetailData['status']
  onStatus: (change: StatusChange, options: Settled) => void
  onArchive: (archive: boolean, options: Settled) => void
}) {
  const row = useRef<HTMLDivElement>(null)
  const lastClick = useRef(-DOUBLE_CLICK_MS)
  const keepFocus = useRef(false)

  // Also when a failed change puts the old buttons back.
  useEffect(() => {
    if (!keepFocus.current || (document.activeElement && document.activeElement !== document.body)) return
    row.current?.querySelector('button')?.focus()
  }, [status])

  const press = (run: (options: Settled) => void) => (event: MouseEvent<HTMLButtonElement>) => {
    // A click by keyboard or screen reader has no detail.
    if (event.detail > 0) {
      if (event.detail > 1 || event.timeStamp - lastClick.current < DOUBLE_CLICK_MS) return
      lastClick.current = event.timeStamp
    }
    keepFocus.current = document.activeElement === event.currentTarget
    run({ onSettled: () => { keepFocus.current = false } })
  }
  const set = (change: StatusChange) => press((options) => onStatus(change, options))
  const ignoreHeldKey = (event: KeyboardEvent) => { if (event.repeat && event.key === 'Enter') event.preventDefault() }

  return (
    <div ref={row} className="flex flex-wrap gap-2" onKeyDown={ignoreHeldKey}>
      {status === 'archived'
        ? <Button variant="outline" onClick={press((options) => onArchive(false, options))}>{t.detail.unarchive}</Button>
        : status === 'resolved' || status === 'ignored'
          ? <Button variant="outline" onClick={set({ status: 'open' })}>{t.detail.reopen}</Button>
          : (
            <>
              <Button onClick={set({ status: 'resolved' })}>{t.detail.resolve}</Button>
              <Button variant="outline" onClick={set({ status: 'resolved', resolved_in_release: 'next' })}>{t.detail.resolveNext}</Button>
              <Button variant="outline" onClick={set({ status: 'ignored' })}>{t.detail.ignore}</Button>
              <Button variant="outline" onClick={press((options) => onArchive(true, options))}>{t.detail.archive}</Button>
            </>
          )}
    </div>
  )
}
