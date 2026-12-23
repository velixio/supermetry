import { createFileRoute } from '@tanstack/react-router'

import { ResetPasswordForm } from '@/features/auth/ResetPasswordForm'
import { postPrivate } from '@/features/auth/api'

export const Route = createFileRoute('/reset/$token')({
  // setup=1 marks the first-password link of a newly created account.
  validateSearch: (search: Record<string, unknown>): { setup?: boolean } =>
    search.setup === 1 || search.setup === '1' || search.setup === true ? { setup: true } : {},
  component: ResetRoute,
})

function ResetRoute() {
  const { token } = Route.useParams()
  const { setup } = Route.useSearch()
  const navigate = Route.useNavigate()
  return (
    <ResetPasswordForm
      setup={setup === true}
      submit={(password) => postPrivate('/api/private/auth/password-reset/confirm', { token, password, sign_in: true })}
      onDone={(signedIn) => void (signedIn
        ? navigate({ to: '/app', replace: true })
        : navigate({ to: '/login', search: { notice: 'reset' }, replace: true }))}
    />
  )
}
