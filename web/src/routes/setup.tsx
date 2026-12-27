import { createFileRoute, redirect, useRouter } from '@tanstack/react-router'

import { Button } from '@/components/ui/button'
import { AuthScreen } from '@/features/auth/AuthScreen'
import { SetupForm } from '@/features/auth/SetupForm'
import { SetupHelp } from '@/features/auth/SetupHelp'
import { fetchNeedsSetupHelp } from '@/features/auth/setupStatus'
import { optionalSearchString } from '@/lib/search'
import { signedInRedirect } from '@/lib/signed-in'
import { en } from '@/messages/en'
import { uiFlows } from '@/messages/uiFlows'

const parseSetupSearch = (value: unknown): { token?: string } => {
  const search = value && typeof value === 'object' ? value as Record<string, unknown> : {}
  return { token: optionalSearchString(search.token) }
}

export const Route = createFileRoute('/setup')({
  validateSearch: parseSetupSearch,
  beforeLoad: async ({ search }) => {
    const destination = await setupRouteDestination(search.token)
    if (destination === '/app' || destination === '/login') throw redirect({ href: destination, replace: true })
    return { destination, setupHelp: destination === 'invalid' && await fetchNeedsSetupHelp() }
  },
  component: SetupPage,
})

export async function setupRouteDestination(
  token: string | undefined,
  fetch: typeof globalThis.fetch = (...args) => globalThis.fetch(...args),
): Promise<'/app' | '/login' | 'invalid' | 'unavailable' | null> {
  const signedIn = await signedInRedirect('/app', fetch)
  if (signedIn) return '/app'
  if (!token) return 'invalid'
  try {
    const response = await fetch('/api/private/setup/status', {
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
    })
    if (!response.ok) return 'unavailable'
    const status = (await response.json()) as { available?: unknown }
    if (typeof status?.available !== 'boolean') return 'unavailable'
    return status.available ? null : 'invalid'
  } catch {
    return 'unavailable'
  }
}

function SetupPage() {
  const { token = '' } = Route.useSearch()
  const router = useRouter()
  const { destination, setupHelp } = Route.useRouteContext()
  const navigate = Route.useNavigate()

  if (destination === 'unavailable') {
    return (
      <AuthScreen title={en.auth.setupHeading} description={en.auth.setupDescription}>
        <p role="alert">{en.auth.setupCheckFailed}</p>
        <Button type="button" onClick={() => void router.invalidate()}>{uiFlows.common.retry}</Button>
      </AuthScreen>
    )
  }
  if (setupHelp) return <SetupHelp onSetupDone={() => void navigate({ to: '/login', replace: true })} />
  if (destination === 'invalid' || !token) return <AuthScreen title={en.auth.setupHeading} description={en.auth.setupDescription}><p role="alert">{en.auth.invalidToken}</p></AuthScreen>

  return <SetupForm token={token} />
}
