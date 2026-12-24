import { lazy, Suspense, useCallback } from 'react'
import { createFileRoute, redirect, useRouter } from '@tanstack/react-router'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { en } from '@/messages/en'
import { NoOrgScreen } from '@/features/lifecycle/NoOrgScreen'
import { landingTarget } from '@/features/sites/landingTarget'
import { parseSitesOverviewSearch } from '@/features/sites/overviewSearch'
import { SitesOverviewLanding } from '@/features/sites/SitesOverviewLanding'
import { meQueryOptions } from '@/lib/me'
import { queryClient } from '@/lib/queryClient'
import { useMe } from './app.$org'
import { routePages } from '@/messages/routePages'

export const Route = createFileRoute('/app/')({
  validateSearch: parseSitesOverviewSearch,
  // Decided before anything is drawn: the organization's sidebar replaces the account sidebar, and with it a menu
  // that is already open. The `/app` route has loaded the account by now.
  beforeLoad: () => {
    const me = queryClient.getQueryData(meQueryOptions.queryKey)
    const target = me && landingTarget(me)
    if (target) throw redirect({ href: target, replace: true })
  },
  component: IndexPage,
})

const Onboarding = lazy(() => import('@/features/sites/Onboarding').then((module) => ({ default: module.Onboarding })))

function IndexPage() {
  const me = useMe()
  const router = useRouter()
  const navigate = useCallback(
    (path: string, replace?: boolean) => {
      if (replace) router.history.replace(path)
      else router.history.push(path)
    },
    [router],
  )

  if (me.isError) {
    return <OnboardingError detail={routePages.accountLoadFailed} />
  }
  // AppLayout waits for me.data; a failed background refetch keeps it, so isError can be set with data.
  if (!me.data) return null

  const membership = me.data.memberships[0]
  const allSites = me.data.memberships.flatMap((item) => item.sites.map((site) => ({ membership: item, site })))
  if (!membership) return <NoOrgScreen navigate={navigate} />
  if (allSites.length > 0) {
    return <SitesOverviewLanding me={me.data} />
  }
  return (
    <Suspense fallback={<p className="text-sm text-muted-foreground" role="status">{en.loadingDashboard}</p>}><Onboarding me={me.data} navigate={navigate} /></Suspense>
  )
}
function OnboardingError({ detail }: { detail: string }) {
  return (
    <PageContainer width="narrow">
      <PageHeader title={en.appName} />
      <p role="alert" className="text-sm text-muted-foreground">{detail}</p>
    </PageContainer>
  )
}
