import { Link } from '@tanstack/react-router'

import { InstallSnippet } from '@/features/sites/SiteInstallStep'
import { pagesSiteSites } from '@/messages/pagesSiteSites'
import { uiFlows } from '@/messages/uiFlows'
import { uiOnboarding } from '@/messages/uiOnboarding'

export type FirstEventOptions = {
  publicId: string
  canEdit: boolean
  demoHref?: string
}

export default function FirstEventCard({ orgId, siteId, publicId, canEdit, allowedHosts, href, demoHref }: FirstEventOptions & {
  orgId: number
  siteId: number
  allowedHosts?: string[]
  href: string
}) {
  const text = uiFlows.install
  return (
    <section className="mx-auto flex w-full min-w-0 max-w-3xl flex-col gap-4 rounded-lg bg-card p-4 text-sm text-card-foreground wrap-anywhere md:p-6">
      {canEdit ? (
        <>
          <div className="space-y-1">
            <h2 className="text-lg font-semibold">{uiOnboarding.install.title}</h2>
            <p>{uiOnboarding.checklist.items.snippet.hint}</p>
          </div>
          <InstallSnippet orgId={orgId} siteId={siteId} publicId={publicId} allowedHosts={allowedHosts} />
        </>
      ) : null}
      <div role="status" className="rounded-lg bg-muted/50 p-3">
        <p className="font-medium">{text.waitingTitle}</p>
        {canEdit ? <p className="text-muted-foreground">{uiOnboarding.install.waitingHint}</p> : null}
      </div>
      <div className="flex flex-wrap gap-x-5 gap-y-2 font-medium underline-offset-4">
        {canEdit ? <Link className="min-h-6 underline" to={href}>{text.viewSteps}</Link> : null}
        {demoHref ? <Link className="min-h-6 underline" to={demoHref}>{pagesSiteSites.demo.choice.explore}</Link> : null}
      </div>
    </section>
  )
}
