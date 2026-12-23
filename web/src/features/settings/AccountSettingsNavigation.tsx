import { Link } from '@tanstack/react-router'

import { routePagesAccount } from '@/messages/routePagesAccount'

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
