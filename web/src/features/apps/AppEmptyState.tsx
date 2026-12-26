import { Link } from '@tanstack/react-router'
import { BugIcon } from 'lucide-react'

import { EmptyState } from '@/components/EmptyState'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { useCanManage } from '@/lib/authorization'
import { appsCore } from '@/messages/appsCore'

export function AppEmptyState({ org, site }: { org: string; site: string }) {
  const t = appsCore.emptyState
  const canManage = useCanManage()
  return (
    <PageContainer>
      <PageHeader title={appsCore.overview.title} />
      <EmptyState icon={BugIcon} title={t.title} description={canManage ? t.description : `${t.description} ${t.askManager}`} action={canManage ? { label: t.setUp, href: `/app/${org}/${site}/settings/installation` } : undefined} />
    </PageContainer>
  )
}

/** The box in place of an empty list. Without a filter it also leads to the setup, or says who can do that, for an app that does not send yet. */
export function AppListEmpty({ text, org, site, filtered = false }: { text: string; org: string; site: string; filtered?: boolean }) {
  const t = appsCore.emptyState
  const canManage = useCanManage()
  return (
    <div className="flex flex-col gap-1 rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">
      <p>{text}</p>
      {filtered ? null : <p>{t.notSending} {canManage ? <Link className="font-medium text-foreground underline underline-offset-4" to="/app/$org/$site/settings/installation" params={{ org, site }}>{t.setupSteps}</Link> : t.askManager}</p>}
    </div>
  )
}
