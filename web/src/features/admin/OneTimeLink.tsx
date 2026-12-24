import { useEffect, useRef, type RefObject } from 'react'

import { Button } from '@/components/ui/button'
import { useCopyStatus } from '@/features/settings/InstallRecipes'
import { uiFlows } from '@/messages/uiFlows'
import { usePasswordLinkState } from './adminApi'

/** A one-time password link to pass on. It goes away once it was used or has expired. */
export function OneTimeLink({ userId, url, resetId, hintId, copyRef }: { userId: number; url: string; resetId?: string; hintId?: string; copyRef?: RefObject<HTMLButtonElement | null> }) {
  const { copied, copy } = useCopyStatus()
  const state = usePasswordLinkState(userId, resetId).data?.state ?? 'open'
  const ended = useRef<HTMLParagraphElement>(null)
  // The copy button may have had the focus; the message in its place takes it, so that it is not lost.
  useEffect(() => { if (state !== 'open' && document.activeElement === document.body) ended.current?.focus({ preventScroll: true }) }, [state])
  return (
    <div className="flex flex-col gap-3">
      <p ref={ended} role="status" tabIndex={-1} className="text-sm text-muted-foreground outline-none empty:hidden">
        {state === 'used' ? uiFlows.admin.linkUsed : state === 'expired' ? uiFlows.admin.linkExpired : null}
      </p>
      {state === 'open' ? (
        <>
          <p id={hintId} className="text-sm text-muted-foreground">{uiFlows.admin.linkHint}</p>
          <code className="rounded-md bg-muted px-3 py-2 text-xs break-all select-all" aria-label={uiFlows.admin.linkTitle}>{url}</code>
          <div className="flex flex-wrap items-center gap-3">
            <Button ref={copyRef} type="button" variant="outline" onClick={() => void copy(url)}>{uiFlows.common.copy}</Button>
            {copied ? <span role="status" className="text-sm text-muted-foreground">{copied === 'yes' ? uiFlows.common.copied : uiFlows.common.copyManual}</span> : null}
          </div>
        </>
      ) : null}
    </div>
  )
}
