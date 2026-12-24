import { createFileRoute, redirect } from '@tanstack/react-router'

import { defaultSearch } from '@/lib/search'

// Funnels once had a tab here that only linked to their page. Old links still lead there.
export const Route = createFileRoute('/app/$org/$site/settings/funnels')({
  beforeLoad: ({ params }) => {
    throw redirect({ to: '/app/$org/$site/funnels', params, search: defaultSearch(), replace: true })
  },
})
