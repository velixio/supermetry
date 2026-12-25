import { createFileRoute } from '@tanstack/react-router'

import { adminSearch } from '@/features/admin/adminSearch'
import { AdminSitesPage } from '@/features/admin/AdminSitesPage'

export const Route = createFileRoute('/app/admin/sites')({ validateSearch: adminSearch('id', 'created_at', 'name', 'storage'), component: SitesRoute })

function SitesRoute() {
  const { q, sort, order } = Route.useSearch()
  const navigate = Route.useNavigate()
  return <AdminSitesPage search={q ?? ''} onSearch={(value) => void navigate({ search: (prev) => ({ ...prev, q: value.trim() || undefined }) })}
      sort={{ sort, order }}
      onSort={(next) => void navigate({ search: (prev) => ({ ...prev, ...next }) })} />
}
