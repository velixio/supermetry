import { createFileRoute } from '@tanstack/react-router'

import { adminSearch } from '@/features/admin/adminSearch'
import { AdminOrganizationsPage } from '@/features/admin/AdminOrganizationsPage'

export const Route = createFileRoute('/app/admin/organizations')({ validateSearch: adminSearch('id', 'created_at', 'name', 'members', 'storage'), component: OrganizationsRoute })

function OrganizationsRoute() {
  const { q, sort, order } = Route.useSearch()
  const navigate = Route.useNavigate()
  return <AdminOrganizationsPage search={q ?? ''} onSearch={(value) => void navigate({ search: (prev) => ({ ...prev, q: value.trim() || undefined }) })}
      sort={{ sort, order }}
      onSort={(next) => void navigate({ search: (prev) => ({ ...prev, ...next }) })} />
}
