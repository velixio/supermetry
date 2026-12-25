import { useEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { Button } from '@/components/ui/button'
import { DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { providerName, providerURL, ssoProblemText } from '@/features/auth/sso'
import { wrapButton } from '@/features/auth/SSOParts'
import { privateRequest } from '@/features/settings/privateApi'
import { ApiProblem } from '@/lib/apiProblem'
import { useInstanceConfig } from '@/lib/instanceConfig'
import { sso } from '@/messages/sso'
import { uiFoundation } from '@/messages/uiFoundation'

const startConfirmation = async () =>
  providerURL(await privateRequest('POST', '/api/private/auth/oidc/begin', { body: { purpose: 'reauth', next: '/sso/done' } }))

/**
 * Confirmation at the sign-in provider, for an account without a password. It happens in a new tab, so
 * that the page here keeps what the person typed.
 */
export function ProviderConfirm({ refused, onContinue, onCancel, start = startConfirmation }: {
  /** How often the request was refused after Continue; null while it runs. */
  refused: number | null
  onContinue: () => void
  /** Gets what the form behind the dialog says then. */
  onCancel: (message: string) => void
  start?: () => Promise<string>
}) {
  const t = sso.confirm
  const name = providerName(useInstanceConfig().data)
  const client = useQueryClient()
  const [opened, setOpened] = useState(false)
  const [starting, setStarting] = useState(false)
  const [blockedURL, setBlockedURL] = useState('')
  const [error, setError] = useState('')
  const next = useRef<HTMLButtonElement>(null)
  const busy = refused === null

  // The person comes back to this button.
  useEffect(() => { if (opened) next.current?.focus() }, [opened])

  async function openProvider() {
    // Browsers allow a new tab only right after the click, before the address is known.
    const tab = window.open('', '_blank')
    setStarting(true)
    setError('')
    setBlockedURL('')
    try {
      const url = await start()
      if (tab) {
        tab.opener = null
        tab.location.replace(url)
      } else {
        setBlockedURL(url)
      }
      setOpened(true)
    } catch (reason) {
      tab?.close()
      setError(ssoProblemText(reason, name))
      // The account got a password or lost its connection elsewhere.
      if (reason instanceof ApiProblem && reason.code === 'sso_not_connected') void client.invalidateQueries({ queryKey: ['me'] })
    } finally {
      setStarting(false)
    }
  }

  const message = error || (refused ? t.notYet : '')
  return (
    <div className="grid gap-4">
      <DialogHeader>
        <DialogTitle>{uiFoundation.reauth.title}</DialogTitle>
        <DialogDescription>{t.description(name)}</DialogDescription>
      </DialogHeader>
      <p role="status" className="text-sm empty:hidden">{opened && !blockedURL && !error ? t.next : null}</p>
      {blockedURL ? <p role="alert" className="text-sm">{t.blocked} <a href={blockedURL} target="_blank" rel="noopener noreferrer" className="font-medium underline underline-offset-4">{t.open(name)}</a></p> : null}
      {message && !busy ? <p key={refused} role="alert" className="text-sm text-destructive">{message}</p> : null}
      {/* Three buttons, one with the provider's name, do not fit next to each other. They stay enabled while
          something runs, so that they keep the focus. */}
      <DialogFooter className="flex-col sm:flex-col">
        {opened ? <Button ref={next} type="button" onClick={() => { if (busy) return; setError(''); onContinue() }} aria-disabled={busy || undefined}>{busy ? uiFoundation.reauth.submitting : t.continue}</Button> : null}
        <Button type="button" className={wrapButton} variant={opened ? 'outline' : 'default'} onClick={() => { if (!busy && !starting) void openProvider() }} aria-disabled={busy || starting || undefined}>{t.open(name)}</Button>
        <Button type="button" variant="outline" onClick={() => onCancel(t.cancelled)} disabled={busy}>{uiFoundation.reauth.cancel}</Button>
      </DialogFooter>
    </div>
  )
}
