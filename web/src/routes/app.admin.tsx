import { createFileRoute, Outlet, redirect } from '@tanstack/react-router'

import { AdminTabs } from '@/features/admin/AdminTabs'
import { ManagedNotice } from '@/features/admin/ManagedNotice'
import { createAuthConfigApi } from '@/features/auth/api'
import { PageContainer } from '@/components/PageContainer'
import { queryClient } from '@/lib/queryClient'
import { meQueryOptions } from './app.$org'

export const Route = createFileRoute('/app/admin')({
  beforeLoad: async ({ location }) => {
    const me = await queryClient.ensureQueryData(meQueryOptions)
    if (!me.user.instance_admin) throw redirect({ to: '/app' })
    // Decided before any admin page mounts, so a managed instance never fires an admin request.
    const config = await queryClient.ensureQueryData({ queryKey: ['auth-config'], queryFn: createAuthConfigApi(), staleTime: 300_000 }).catch(() => undefined)
    if (config?.managed === true) return { managed: true }
    if (location.pathname === '/app/admin' || location.pathname === '/app/admin/') throw redirect({ to: '/app/admin/users' })
    return { managed: false }
  },
  component: AdminLayout,
})

// Content inside the app shell: the administration section tabs and the page.
function AdminLayout() {
  const { managed } = Route.useRouteContext()
  if (managed) return <ManagedNotice />
  return (
    <PageContainer width="narrow">
      <AdminTabs />
      <Outlet />
    </PageContainer>
  )
}
