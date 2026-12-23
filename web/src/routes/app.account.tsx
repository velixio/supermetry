import { createFileRoute, Outlet, redirect, useRouter } from '@tanstack/react-router'
import { PageContainer } from '@/components/PageContainer'
import { DeletedOrgsList } from '@/features/lifecycle/DeletedOrgsList'
import { AccountSettingsNavigation } from '@/features/settings/AccountSettingsNavigation'
import { queryClient } from '@/lib/queryClient'
import { meQueryOptions } from './app.$org'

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
