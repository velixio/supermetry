import { createFileRoute, redirect } from '@tanstack/react-router'

import { defaultSearch } from '@/lib/search'

// Goals once had a tab here that only linked to their page. Old links still lead there.
export const Route = createFileRoute('/app/$org/$site/settings/goals')({
  beforeLoad: ({ params }) => {
    throw redirect({ to: '/app/$org/$site/goals', params, search: defaultSearch(), replace: true })
  },
})
