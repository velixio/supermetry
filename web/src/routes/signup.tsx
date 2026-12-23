import { useEffect, useState } from 'react'
import { createFileRoute, redirect } from '@tanstack/react-router'

import { SignupPageContent } from '@/features/auth/SignupPageContent'
import { createAuthConfigApi, postPrivate, type SignupMode } from '@/features/auth/api'
import { needsSetupHelp } from '@/features/auth/setupStatus'
import { resetAfterLogin } from '@/lib/session-lifecycle'
import { signedInRedirect } from '@/lib/signed-in'
import { applyPreferredTheme } from '@/lib/theme'

export const Route = createFileRoute('/signup')({
  beforeLoad: async () => {
    const target = await signedInRedirect('/app')
    if (target) throw redirect({ href: target, replace: true })
  },
  component: SignupPage,
})

function SignupPage() {
  const navigate = Route.useNavigate()
  const [signup, setSignup] = useState<SignupMode>()
  const [setupHelp, setSetupHelp] = useState(false)
  const [configFailed, setConfigFailed] = useState(false)
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    let active = true
    setConfigFailed(false)
    void createAuthConfigApi()()
      .then((config) => {
        if (!active) return
        setSignup(config.signup)
        setSetupHelp(needsSetupHelp(config))
      })
      .catch(() => {
        if (active) setConfigFailed(true)
      })
    return () => {
      active = false
    }
  }, [attempt])

  return (
    <SignupPageContent
      signup={signup}
      setupHelp={setupHelp}
      onSetupDone={() => void navigate({ to: '/login', replace: true })}
      configFailed={configFailed}
      onRetryConfig={() => setAttempt((value) => value + 1)}
      submit={(input) => postPrivate('/api/private/auth/signup', input)}
      onSuccess={() => {
        resetAfterLogin()
        applyPreferredTheme()
        void navigate({ to: '/', replace: true })
      }}
    />
  )
}
