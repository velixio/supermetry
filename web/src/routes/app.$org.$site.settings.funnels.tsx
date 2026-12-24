import { createFileRoute, redirect } from '@tanstack/react-router'

import { navigationSearch } from '@/components/Sidebar'

// Funnels once had a tab here that only linked to their page. Old links still lead there.
export const Route = createFileRoute('/app/$org/$site/settings/funnels')({
  beforeLoad: ({ params }) => {
    throw redirect({ to: '/app/$org/$site/funnels', params, search: navigationSearch('/funnels'), replace: true })
  },
})
