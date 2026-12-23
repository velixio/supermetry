import { createFileRoute } from '@tanstack/react-router'
import { useQuery } from '@tanstack/react-query'

import { resetAfterLogin, requestLogout } from '@/lib/session-lifecycle'
import { applyPreferredTheme } from '@/lib/theme'

import { InvitationPage, type InvitationPreview, type SignedInUser } from '@/features/auth/InvitationPage'
import { postPrivate } from '@/features/auth/api'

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
  const acceptPath = `/api/private/invitations/${encodeURIComponent(token)}/accept`
  return (
    <InvitationPage
      token={token}
      preview={preview.data}
      previewFailed={preview.isError}
      loading={preview.isPending || user.isPending}
      user={user.data ?? null}
      accept={(body) => postPrivate(acceptPath, body)}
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
