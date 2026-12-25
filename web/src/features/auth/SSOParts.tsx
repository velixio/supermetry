import { type FormEvent, type ReactNode, useEffect, useRef, useState } from 'react'
import { LoaderCircleIcon } from 'lucide-react'

import { SecondFactorField, secondFactorCode } from '@/components/SecondFactorField'
import { Button } from '@/components/ui/button'
import { FieldError, FieldGroup } from '@/components/ui/field'
import { ApiProblem } from '@/lib/apiProblem'
import { cn } from '@/lib/utils'
import { en } from '@/messages/en'
import { sso } from '@/messages/sso'
import { uiFoundation } from '@/messages/uiFoundation'

import { authProblemMessage } from './api'
import { ssoReason } from './sso'

/** A provider's name can be long: wrap instead of widening a narrow page. */
export const wrapButton = 'h-auto min-h-9 max-w-full whitespace-normal'

/** What happened at the provider. It is there when the page opens, so it takes the focus to be read out. */
export function OutcomeMessage({ children, error = false, className }: { children: ReactNode; error?: boolean; className?: string }) {
  const message = useRef<HTMLParagraphElement>(null)
  useEffect(() => message.current?.focus(), [])
  return (
    <p ref={message} tabIndex={-1} role={error ? 'alert' : 'status'} className={cn('rounded-lg bg-muted/40 p-3 text-sm outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50', className)}>
      {children}
    </p>
  )
}

export function OrSeparator() {
  return (
    <div className="flex items-center gap-3 text-xs text-muted-foreground">
      <span aria-hidden="true" className="h-px flex-1 bg-border" />{sso.or}<span aria-hidden="true" className="h-px flex-1 bg-border" />
    </div>
  )
}

/** The second factor after the provider. `onEnded` gets the reason when the visit can no longer be used. */
export function SSOCodeForm({ submit, onDone, onEnded }: {
  submit: (code: string) => Promise<string>
  onDone: (next: string) => void
  onEnded: (reason: string) => void
}) {
  const [pending, setPending] = useState(false)
  const [error, setError] = useState('')

  async function send(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const code = secondFactorCode(event.currentTarget)
    setPending(true)
    setError('')
    try {
      onDone(await submit(code))
    } catch (reason) {
      if (!(reason instanceof ApiProblem)) setError(en.auth.networkError)
      else if (reason.status === 401 && reason.code?.startsWith('sso_')) onEnded(ssoReason(reason))
      else setError(reason.status === 401 ? uiFoundation.reauth.invalid : authProblemMessage(reason))
    } finally {
      setPending(false)
    }
  }

  return (
    <form onSubmit={(event) => void send(event)}>
      <FieldGroup>
        <SecondFactorField autoFocus onSwitch={() => setError('')} />
        {error ? <FieldError>{error}</FieldError> : null}
        <Button type="submit" disabled={pending}>
          {pending ? <LoaderCircleIcon data-icon="inline-start" className="animate-spin" /> : null}
          {pending ? en.auth.verifying : en.auth.verify}
        </Button>
      </FieldGroup>
    </form>
  )
}
