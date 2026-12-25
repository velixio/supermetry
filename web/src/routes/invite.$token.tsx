import { useEffect, useState } from 'react'
import { createFileRoute } from '@tanstack/react-router'
import { useQuery } from '@tanstack/react-query'

import { resetAfterLogin, requestLogout } from '@/lib/session-lifecycle'
import { applyPreferredTheme } from '@/lib/theme'

import { postPrivate, settingsPatience } from '@/features/auth/api'
// In its own file, because what a route file exports is part of the first load.
import { InvitationPage, type InvitationPreview, type SignedInUser } from '@/features/auth/InvitationPage'
import { startInvitation } from '@/features/auth/sso'
import { forgetNext } from '@/features/auth/ssoSearch'
import { useInstanceConfig } from '@/lib/instanceConfig'

export const Route = createFileRoute('/invite/$token')({
  component: InvitationRoute,
})

async function getJSON<T>(path: string): Promise<{ status: number; body: T | null }> {
  const response = await fetch(path, { credentials: 'same-origin', headers: { Accept: 'application/json' } })
  if (!response.ok) return { status: response.status, body: null }
  return { status: response.status, body: (await response.json()) as T }
}

async function loadPreview(token: string): Promise<InvitationPreview | null> {
  const { status, body } = await getJSON<InvitationPreview>(`/api/private/invitations/${encodeURIComponent(token)}`)
  if (status === 404 || status === 400) return null
  if (!body || typeof body.org_name !== 'string' || typeof body.email !== 'string') throw new Error('invitation unavailable')
  return body
}

// Checked without the API client: being signed out is normal on this page.
async function loadSignedInUser(): Promise<SignedInUser> {
  try {
    const { body } = await getJSON<{ user?: { email?: string } }>('/api/private/me')
    return typeof body?.user?.email === 'string' ? { email: body.user.email } : null
  } catch {
    return null
  }
}

function InvitationRoute() {
  const { token } = Route.useParams()
  const navigate = Route.useNavigate()
  const preview = useQuery({ queryKey: ['invitation-preview', token], queryFn: () => loadPreview(token), retry: false, staleTime: Infinity })
  const user = useQuery({ queryKey: ['invitation-user'], queryFn: loadSignedInUser, retry: false, staleTime: 0 })
  const config = useInstanceConfig()
  // A slow answer about the settings does not hold the form back; the page takes it when it comes.
  const [patient, setPatient] = useState(true)
  useEffect(() => {
    if (!config.isPending) return
    const timer = setTimeout(() => setPatient(false), settingsPatience)
    return () => clearTimeout(timer)
  }, [config.isPending])
  // Late are settings that are missing when the form first appears, not those that came while the invitation loaded.
  const loaded = !preview.isPending && !user.isPending
  const [settingsLate, setSettingsLate] = useState<boolean>()
  if (settingsLate === undefined && loaded && !(config.isPending && patient)) setSettingsLate(!config.data)
  const acceptPath = `/api/private/invitations/${encodeURIComponent(token)}/accept`
  return (
    <InvitationPage
      token={token}
      preview={preview.data}
      previewFailed={preview.isError}
      loading={!loaded || settingsLate === undefined}
      settingsLate={settingsLate}
      user={user.data ?? null}
      sso={config.data?.sso}
      passwordOff={Boolean(config.data?.sso && config.data.password_signin)}
      accept={(body) => postPrivate(acceptPath, body)}
      acceptAtProvider={async () => {
        const url = await startInvitation(token)
        // From an earlier visit in this tab, perhaps of someone else.
        forgetNext()
        window.location.assign(url)
      }}
      signIn={(email, password) => postPrivate('/api/private/auth/login', { email, password })}
      onJoined={(slug) => {
        resetAfterLogin()
        applyPreferredTheme()
        window.location.assign(slug ? `/app/${encodeURIComponent(slug)}` : '/app')
      }}
      onNeedsSignIn={() => void navigate({ to: '/login', search: { notice: 'invite' }, replace: true })}
      onSignOut={() => void requestLogout(`/invite/${encodeURIComponent(token)}`)}
    />
  )
}
