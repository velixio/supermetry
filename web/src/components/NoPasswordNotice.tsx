import { useContext, useEffect, useState } from 'react'
import { QueryClientContext, useQuery } from '@tanstack/react-query'

import { createAuthConfigApi } from '@/features/auth/api'
import type { Me } from '@/lib/me'
import { queryClient } from '@/lib/queryClient'
import { uiFlows } from '@/messages/uiFlows'
import { uiFoundation } from '@/messages/uiFoundation'

/**
 * How the account confirms an important action: with its password; at the sign-in provider, for which the
 * form sends its request without a password and useReauth handles the refusal; or not at all until it has
 * a password. The app shell loads the account before any page, so this reads what is there and never fetches.
 */
export function useProof(): 'password' | 'provider' | 'none' {
  const user = useContext(QueryClientContext)?.getQueryData<Me>(['me'])?.user
  // An older server does not send password_set.
  return user?.password_set !== false ? 'password' : user.sso_linked ? 'provider' : 'none'
}

/** Takes the place of a password field for an account that cannot confirm anything, and says how to get a password. `id` is for a dialog that it describes. */
export function NoPasswordNotice({ id }: { id?: string }) {
  const config = useQuery({ queryKey: ['auth-config'], queryFn: createAuthConfigApi(), staleTime: 300_000, retry: 1 }, useContext(QueryClientContext) ?? queryClient)
  const command = 'supermetry user reset-password --email'
  // Usually they are there at once. If they do not come, for example without a connection, the careful advice is right.
  const [late, setLate] = useState(false)
  useEffect(() => {
    const timer = setTimeout(() => setLate(true), 2_000)
    return () => clearTimeout(timer)
  }, [])
  if (config.isPending && !late) return id ? <p id={id} role="note" className="text-sm" /> : null
  // Signing out is advice only for a server that certainly lets people in with a password.
  return <p id={id} role="note" className="text-sm">{config.data && !config.data.password_signin ? uiFoundation.noPassword(uiFlows.auth.forgotLink, command) : uiFoundation.noPasswordStay(command)}</p>
}
