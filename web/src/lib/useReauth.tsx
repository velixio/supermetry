import { useCallback, useMemo, useRef, useState, type ReactElement } from 'react'

import { ReauthDialog } from '@/components/ReauthDialog'

import { ApiProblem } from './apiProblem'
import { isReauthRequired, postReauth, type ReauthSubmit } from './reauth'

/**
 * Wraps a sensitive request. If it fails with code "reauth_required", opens the confirmation dialog.
 * With a password, retries the request exactly once after the server accepts it. An account that confirms
 * at the sign-in provider does that in another tab, so only the request itself can tell whether it is
 * done: the dialog stays open and the request is retried each time the person continues.
 * Cancelling rejects with an error that isReauthRequired recognizes.
 *
 *   const { withReauth, reauthDialog } = useReauth()
 *   const revoke = (id) => withReauth(() => revokeKey.mutateAsync(id))
 *   return <>{...}{reauthDialog}</>
 */
export function useReauth(submit: ReauthSubmit = postReauth, options: { requireTotp?: boolean } = {}): {
  withReauth: <T>(run: () => Promise<T>) => Promise<T>
  reauthDialog: ReactElement
} {
  const [open, setOpen] = useState(false)
  // How often the person continued without having confirmed; null while a retry runs.
  const [refused, setRefused] = useState<number | null>(0)
  const pending = useRef<{ resolve: (again: boolean) => void; reject: (e: unknown) => void } | null>(null)
  const original = useRef<unknown>(null)

  const withReauth = useCallback(async function withReauth<T>(run: () => Promise<T>): Promise<T> {
    try {
      return await run()
    } catch (error) {
      if (!isReauthRequired(error)) throw error
      original.current = error
    }
    for (let attempt = 1; ; attempt++) {
      const again = await new Promise<boolean>((resolve, reject) => {
        pending.current = { resolve, reject }
        setRefused(attempt - 1)
        setOpen(true)
      })
      try {
        const result = await run()
        setOpen(false)
        return result
      } catch (error) {
        if (again && isReauthRequired(error)) continue
        setOpen(false)
        throw error
      }
    }
  }, [])

  const reauthDialog = useMemo(
    () => (
      <ReauthDialog
        open={open}
        requireTotp={options.requireTotp}
        refused={refused}
        onSubmit={async (values) => {
          await submit(values)
          setOpen(false)
          pending.current?.resolve(false)
          pending.current = null
        }}
        onContinue={() => {
          setRefused(null)
          pending.current?.resolve(true)
          pending.current = null
        }}
        onCancel={(message) => {
          setOpen(false)
          pending.current?.reject(message ? new ApiProblem(403, { code: 'reauth_required', detail: message }) : original.current)
          pending.current = null
        }}
      />
    ),
    [open, refused, submit, options.requireTotp],
  )

  return { withReauth, reauthDialog }
}
