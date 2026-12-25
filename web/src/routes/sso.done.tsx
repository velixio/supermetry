import { createFileRoute } from '@tanstack/react-router'

// In its own file, because what a route file exports is part of the first load.
import { ConfirmationResult } from '@/features/auth/ConfirmationResult'
import { providerName, useSSOOutcome } from '@/features/auth/sso'
import { parseSSOSearch } from '@/features/auth/ssoSearch'
import { useInstanceConfig } from '@/lib/instanceConfig'

// The tab in which an important action was confirmed at the provider ends here. The action itself waits in
// the tab that opened this one.
export const Route = createFileRoute('/sso/done')({
  validateSearch: parseSSOSearch,
  component: DoneRoute,
})

function DoneRoute() {
  const search = Route.useSearch()
  const navigate = Route.useNavigate()
  const outcome = useSSOOutcome(search, () => void navigate({ search: {}, replace: true }))
  const config = useInstanceConfig()
  // The provider's name is part of the message, which is read out as soon as it appears.
  if (config.isPending) return null
  return <ConfirmationResult outcome={outcome} name={providerName(config.data)} />
}
