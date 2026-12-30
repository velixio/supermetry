import { createFileRoute } from '@tanstack/react-router'
import { useEffect } from 'react'

import { adminSearch } from '@/features/admin/adminSearch'
import { AdminUsersPage } from '@/features/admin/AdminUsersPage'
import { readOrder, rememberOrder } from '@/lib/listOrder'
import { useMe } from './app.$org'

const validateSearch = adminSearch('id', 'created_at', 'last_login_at', 'email', 'name')
export const Route = createFileRoute('/app/admin/users')({ validateSearch, component: UsersRoute })

function UsersRoute() {
  const me = useMe()
  const { q, sort, order } = Route.useSearch()
  const [field, direction] = readOrder('admin.users')?.split(':') ?? []
  const preferred = validateSearch({ sort: field, order: direction })
  const navigate = Route.useNavigate()
  const activeSort = sort ?? preferred.sort ?? 'last_login_at'
  const activeOrder = order ?? (sort ? 'asc' : preferred.order ?? 'desc')
  useEffect(() => {
    if (!sort) void navigate({ replace: true, search: (prev) => ({ ...prev, sort: activeSort, order: activeOrder }) })
  }, [navigate, sort, activeSort, activeOrder])
  return (
    <AdminUsersPage
      currentUserId={me.data?.user.id}
      adminTotpEnabled={Boolean(me.data?.user.totp_enabled)}
      search={q ?? ''}
      onSearch={(value) => void navigate({ search: (prev) => ({ ...prev, q: value.trim() || undefined }) })}
      sort={{ sort: activeSort, order: activeOrder }}
      onSort={(next) => {
        if (next.sort && next.order) rememberOrder('admin.users', next.sort + ':' + next.order)
        void navigate({ search: (prev) => ({ ...prev, ...next }) })
      }}
    />
  )
}
