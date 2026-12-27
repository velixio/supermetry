import { createFileRoute, useNavigate } from '@tanstack/react-router'

import { PageHeader } from '@/components/PageHeader'
import { otlpEndpoint } from '@/features/apps/sdkSnippets'
import { LogSearch, type LogRange } from '@/features/obs/logs/LogSearch'
import { useSite } from '@/features/settings/routeContext'
import { searchEnum, searchString } from '@/lib/search'
import { obsLogs as t } from '@/messages/obsLogs'
import { routePages } from '@/messages/routePages'
import { routePagesSite } from '@/messages/routePagesSite'

export const Route = createFileRoute('/app/$org/$site/obs/logs')({
  validateSearch: (search: Record<string, unknown>): { q?: string; range?: LogRange } => ({
    q: searchString(search.q).slice(0, 300) || undefined,
    range: searchEnum(search.range, ['1h', '24h', '7d'], '24h'),
  }),
  component: LogsRoute,
})

function LogsRoute() {
  const { org, site: slug } = Route.useParams()
  const { q, range } = Route.useSearch()
  const navigate = useNavigate({ from: Route.fullPath })
  const { site } = useSite(org, slug)
  if (!site || site.kind !== 'app') return <p className="text-sm text-muted-foreground">{routePages.appsOnly}</p>
  return (
    <div className="flex flex-col gap-4">
      <PageHeader description={t.description} title={t.title} />
      <p className="text-sm text-muted-foreground">{routePagesSite.logs.otlpUrl} <code className="font-mono">{otlpEndpoint(window.location.origin, site.id)}</code></p>
      <LogSearch key={q ?? ''} org={org} site={slug} siteId={site.id} timezone={site.timezone ?? 'UTC'} initialQuery={q ?? ''}
        range={range} onRangeChange={(range) => void navigate({ search: { q, range }, replace: true })}
        onQueryChange={(next) => void navigate({ search: { q: next || undefined, range }, replace: true })} />
    </div>
  )
}
