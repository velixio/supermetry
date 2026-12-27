import { useEffect, useState } from 'react'
import { createFileRoute, redirect, useRouter } from '@tanstack/react-router'

import { LoginForm, type LoginNotice } from '@/features/auth/LoginForm'
import { createAuthConfigApi, inTime, postPrivate, type AuthConfig } from '@/features/auth/api'
import { safeAuthNext } from '@/features/auth/navigation'
import { StillSignedIn } from '@/features/auth/StillSignedIn'
import { useSSOOutcome } from '@/features/auth/sso'
import { forgetNext, parseSSOSearch, rememberedNext, rememberNext, type SSOSearch } from '@/features/auth/ssoSearch'
import { SetupHelp } from '@/features/auth/SetupHelp'
import { needsSetupHelp } from '@/features/auth/setupStatus'
import { optionalSearchString } from '@/lib/search'
import { resetAfterLogin } from '@/lib/session-lifecycle'
import { applyPreferredTheme, useTheme } from '@/lib/theme'
import { routePagesAuth } from '@/messages/routePagesAuth'

const notices: readonly LoginNotice[] = ['reset', 'invite', 'impersonation', 'setup']

const parseLoginSearch = (value: unknown): { next?: string; notice?: LoginNotice } & SSOSearch => {
  const search = value && typeof value === 'object' ? value as Record<string, unknown> : {}
  return {
    next: optionalSearchString(search.next),
    notice: notices.find((item) => item === search.notice),
    ...parseSSOSearch(value),
  }
}

type LoginMembership = { org: { slug: string } }

/** Pages under /app that belong to no organization; each checks by itself who may see it. */
const ownPages = new Set(['account', 'admin', 'github-stars'])

function targetOrganization(target: string): string | undefined {
  const match = /^\/app\/([^/]+)(?:\/|$)/.exec(new URL(target, window.location.origin).pathname)
  if (!match || ownPages.has(match[1])) return undefined
  try { return decodeURIComponent(match[1]) } catch { return match[1] }
}

function permittedTarget(target: string, memberships: LoginMembership[]): string {
  const org = targetOrganization(target)
  return !org || memberships.some((membership) => membership.org.slug === org) ? target : '/app'
}

async function signedIn(target: string): Promise<{ target: string; email: string } | null> {
  try {
    const response = await fetch('/api/private/me', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
    if (!response.ok) return null
    const body = await response.json() as { user?: { email?: string }; memberships?: LoginMembership[] }
    if (!body?.user || !Array.isArray(body.memberships)) return null
    return { target: permittedTarget(target, body.memberships), email: body.user.email ?? '' }
  } catch { return null }
}

export const Route = createFileRoute('/login')({
  validateSearch: parseLoginSearch,
  beforeLoad: async ({ search }) => {
    // Halfway through a sign-in: only the code is missing.
    if (search.sso === 'code') return
    // The server comes back from a failed visit without `next`.
    const found = await signedIn(safeAuthNext(search.next ?? (search.sso_error ? rememberedNext() : undefined) ?? '/app'))
    if (!found) return
    // Kept for a reload that shows the failure again, but not when it is a page this person cannot open.
    if (!search.sso_error || found.target === '/app') forgetNext()
    // The reason stays in the address: without it, this check would run again and go on to the app.
    if (search.sso_error) return { stillSignedIn: found }
    throw redirect({ href: found.target, replace: true })
  },
  // The settings usually arrive before the page appears, so that no password form shows up and goes away again.
  // A slow answer does not hold the form back; the page takes it when it comes.
  loader: async () => {
    const answer: Promise<AuthConfig | null> = createAuthConfigApi()().catch(() => null)
    return { answer, inTime: await inTime(answer) }
  },
  shouldReload: false,
  gcTime: 0,
  component: LoginRoute,
})

function LoginRoute() {
  const stillSignedIn = Route.useRouteContext()?.stillSignedIn
  return stillSignedIn ? <FailedWhileSignedIn {...stillSignedIn} /> : <LoginPage />
}

function FailedWhileSignedIn({ target, email }: { target: string; email: string }) {
  const { sso_error: reason = '' } = Route.useSearch()
  const { answer, inTime } = Route.useLoaderData()
  const [config, setConfig] = useState(inTime)
  useEffect(() => {
    let active = true
    void answer.then((late) => { if (active) setConfig(late) })
    return () => { active = false }
  }, [answer])
  return <StillSignedIn reason={reason} email={email} next={target} config={config} />
}

function LoginPage() {
  const { theme } = useTheme()
  const search = Route.useSearch()
  const router = useRouter()
  const { answer, inTime } = Route.useLoaderData()
  const [config, setConfig] = useState(inTime)
  const [setupHelp, setSetupHelp] = useState(inTime ? needsSetupHelp(inTime) : false)
  const [announced, setAnnounced] = useState(false)
  useEffect(() => {
    if (inTime !== undefined) return
    let active = true
    void answer.then((late) => {
      if (!active) return
      setConfig(late)
      setSetupHelp(late ? needsSetupHelp(late) : false)
    })
    return () => { active = false }
  }, [answer, inTime])
  useEffect(() => {
    const timer = setTimeout(() => setAnnounced(true), 100)
    return () => clearTimeout(timer)
  }, [])
  // `sso=code` stays: without it a reload, or this change of the address itself, would send someone who is already
  // signed in to the app, and the code would never be asked for.
  const outcome = useSSOOutcome(search, () => { if (search.sso !== 'code') void router.navigate({ to: '/login', search: ({ sso: _, sso_error: __, ...rest }: SSOSearch) => rest, replace: true }) })
  const [next] = useState(() => safeAuthNext(search.next ?? (outcome.sso_error || outcome.sso === 'code' ? rememberedNext() : undefined) ?? '/app'))
  useEffect(forgetNext, [])

  // Screen readers read out only what changes in a live region, so it has to be there, empty, before the text.
  return <>
    <span role="status" className="sr-only">{setupHelp && announced ? routePagesAuth.setupHelp.title : null}</span>
    {setupHelp ? <SetupHelp onSetupDone={() => setSetupHelp(false)} /> : <LoginForm
      theme={theme}
      login={(credentials) => postPrivate('/api/private/auth/login', credentials)}
      next={next}
      onSuccess={async (next) => {
        resetAfterLogin()
        applyPreferredTheme()
        if (next.startsWith('/api/')) window.location.assign(next)
        else router.history.replace((await signedIn(next))?.target ?? '/app')
      }}
      signup={config === undefined ? undefined : config?.signup ?? 'invite'}
      notice={search.notice}
      sso={config?.sso}
      settingsLate={inTime === undefined}
      passwordSignIn={config?.password_signin}
      codeAfterProvider={outcome.sso === 'code'}
      providerError={outcome.sso_error}
      onProvider={() => rememberNext(next)}
    />}
  </>
}
