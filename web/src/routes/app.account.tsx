import { createFileRoute, Link, Outlet, redirect, useRouter } from '@tanstack/react-router'
import { PageContainer } from '@/components/PageContainer'
import { DeletedOrgsList } from '@/features/lifecycle/DeletedOrgsList'
import { queryClient } from '@/lib/queryClient'
import { meQueryOptions } from './app.$org'
import { routePagesAccount } from '@/messages/routePagesAccount'

export const Route = createFileRoute('/app/account')({
  beforeLoad: async ({ location }) => {
    if (location.pathname === '/app/account' || location.pathname === '/app/account/') {
      throw redirect({ to: '/app/account/profile' })
    }
    await queryClient.ensureQueryData(meQueryOptions)
  },
  component: AccountLayout,
})

// Content inside the app shell: the account section tabs, the page, and restorable organizations.
function AccountLayout() {
  const router = useRouter()
  return (
    <PageContainer width="narrow">
      <AccountSettingsNavigation />
      <Outlet />
      <DeletedOrgsList navigate={(path) => router.history.push(path)} />
    </PageContainer>
  )
}

export function AccountSettingsNavigation() {
  const t = routePagesAccount.nav
  return (
    <nav aria-label={t.label} className="flex flex-wrap gap-1">
      {([
        ['/app/account/profile', t.profile], ['/app/account/security', t.security], ['/app/account/sessions', t.sessions], ['/app/account/notifications', t.notifications],
      ] as const).map(([to, label]) => (
        <Link key={to} to={to} className="inline-flex max-sm:min-h-11 items-center rounded-md px-3 text-sm hover:bg-muted" activeProps={{ className: 'bg-muted font-medium', 'aria-current': 'page' }}>{label}</Link>
      ))}
    </nav>
  )
}
