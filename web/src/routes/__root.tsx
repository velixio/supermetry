import { Outlet, createRootRoute, useRouter } from '@tanstack/react-router'

import { SessionBoundary } from '@/lib/session-lifecycle'
import { NotFoundPage, RouteErrorPage } from '@/components/NotFound'

export const Route = createRootRoute({
  component: RootLayout,
  errorComponent: RootError,
  notFoundComponent: NotFoundPage,
})

function RootLayout() {
  return <SessionBoundary><Outlet /></SessionBoundary>
}

/** "Try again" loads the route again too: the error may come from its `beforeLoad`, which `reset` alone does not repeat. */
function RootError({ error, reset }: { error: unknown; reset: () => void }) {
  const router = useRouter()
  return <RouteErrorPage error={error} reset={() => { void router.invalidate().finally(reset) }} />
}
