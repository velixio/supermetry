import { Link } from '@tanstack/react-router'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { appsCore } from '@/messages/appsCore'

export function AppEmptyState({ org, site }: { org: string; site: string }) {
  const t = appsCore.emptyState
  return (
    <PageContainer>
      <PageHeader title={t.title} description={t.description} />
      <Link className="text-sm font-medium underline" to="/app/$org/$site/settings/installation" params={{ org, site }}>{t.setUp}</Link>
    </PageContainer>
  )
}
