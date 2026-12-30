import { createFileRoute } from '@tanstack/react-router'
import { useEffect } from 'react'

import { IssueDetail } from '@/features/apps/IssueDetail'
import { appSearchInput, parseAppSearch } from '@/features/apps/search'
import { useSite } from '@/features/settings/routeContext'
import { readOrder, rememberOrder } from '@/lib/listOrder'
import { routePages } from '@/messages/routePages'

export const Route = createFileRoute('/app/$org/$site/issues/$issue')({
  validateSearch: (raw) => ({
    ...appSearchInput(raw),
    ...(raw.eventOrder === 'oldest' || raw.eventOrder === 'newest' ? { eventOrder: raw.eventOrder } : {}),
  }),
  component: IssueDetailRoute,
})

function IssueDetailRoute() {
  const { org, site: slug, issue } = Route.useParams()
  const raw = Route.useSearch()
  const search = parseAppSearch(raw)
  const key = `events.${org}.${slug}`
  const eventOrder = (raw.eventOrder ?? readOrder(key)) === 'oldest' ? 'oldest' : 'newest'
  const navigate = Route.useNavigate()
  useEffect(() => {
    if (!raw.eventOrder) void navigate({ replace: true, search: (prev) => ({ ...prev, eventOrder }) })
  }, [navigate, raw.eventOrder, eventOrder])
  const { membership, site } = useSite(org, slug)
  const issueId = Number(issue)
  if (!site || site.kind !== 'app' || !Number.isInteger(issueId)) return <p className="text-sm text-muted-foreground">{routePages.appsOnly}</p>
  return <IssueDetail key={issueId} org={org} site={slug} siteId={site.id} issueId={issueId} timezone={site.timezone ?? 'UTC'} search={search} eventOrder={eventOrder}
    onEventOrder={(order) => {
      rememberOrder(key, order)
      void navigate({ resetScroll: false, search: { ...appSearchInput({ ...search }), eventOrder: order } })
    }}
    onSearch={(next) => void navigate({ search: { ...appSearchInput({ ...next }), eventOrder } })} canEdit={membership?.role !== 'viewer'} />
}
