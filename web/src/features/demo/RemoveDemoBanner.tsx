import { useState } from 'react'
import { skipToken, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import { ConfirmDangerDialog } from '@/components/ConfirmDangerDialog'
import { Button } from '@/components/ui/button'
import type { Pixel } from '@/features/pixels/api'
import { deleteSite, getSite } from '@/features/sites/api'
import { canCreateSites, type Membership, type Site } from '@/lib/me'
import { isReauthRequired } from '@/lib/reauth'
import { useReauth } from '@/lib/useReauth'
import { pagesSiteSites } from '@/messages/pagesSiteSites'

function storageKey(orgId: number, publicId: string): string {
  return `supermetry:demo-banner:${orgId}:${publicId}`
}

function keptDemo(key: string): boolean {
  try {
    return localStorage.getItem(key) === 'keep'
  } catch {
    return false
  }
}

export function RemoveDemoBanner({ routeId, currentSite, membership }: {
  routeId: string
  currentSite?: Site
  membership: Membership
}) {
  const dashboard = routeId === '/app/$org/$site/'
  if (!dashboard && routeId !== '/app/$org/sites/' && routeId !== '/app/') return null
  if (!canCreateSites(membership.role)) return null
  if (dashboard && (!currentSite || currentSite.is_demo)) return null
  const demo = membership.sites.find((site) => site.is_demo)
  if (!demo || !membership.sites.some((site) => !site.is_demo)) return null

  const orgId = membership.org.id
  const key = storageKey(orgId, demo.public_id ?? String(demo.id))
  return <RemovalPrompt key={key} keepKey={key} orgId={orgId} demoId={demo.id} site={dashboard ? currentSite : undefined} />
}

function RemovalPrompt({ keepKey, orgId, demoId, site }: {
  keepKey: string
  orgId: number
  demoId: number
  site?: Site
}) {
  const t = pagesSiteSites.demo.removeBanner
  const confirmation = pagesSiteSites.demo.banner
  const [hidden, setHidden] = useState(() => keptDemo(keepKey))
  const siteId = site?.id
  const pixels = useQuery<Pixel[]>({ queryKey: ['pixels', siteId], queryFn: skipToken })
  const { data } = useQuery({
    queryKey: ['tracking-status', siteId],
    queryFn: () => getSite(siteId!, orgId),
    enabled: !hidden && siteId !== undefined && site?.kind !== 'pixel',
  })
  const queryClient = useQueryClient()
  const { withReauth, reauthDialog } = useReauth()
  const remove = useMutation({
    mutationFn: () => withReauth(() => deleteSite(demoId, orgId)),
    onSuccess: async () => {
      setHidden(true)
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['me'] }),
        queryClient.invalidateQueries({ queryKey: ['sites', 'overview'] }),
      ])
    },
  })

  if (hidden) return null
  const received = site?.kind === 'pixel'
    ? pixels.data?.some((pixel) => pixel.total > 0)
    : data?.install_status === 'receiving' || data?.install_status === 'quiet'
  if (site && !received) return null

  function keep() {
    setHidden(true)
    try {
      localStorage.setItem(keepKey, 'keep')
    } catch {
      // Storage can be unavailable in privacy modes; the in-memory choice still applies.
    }
  }

  return (
    <div className="mb-3 flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/50 px-3 py-1.5 text-sm">
      {reauthDialog}
      <span>{siteId === undefined ? confirmation.confirmTitle : t.title}</span>
      <div className="flex flex-wrap gap-2">
        <ConfirmDangerDialog
          trigger={<Button type="button" size="sm" variant="outline" disabled={remove.isPending}>{remove.isPending ? t.removing : t.remove}</Button>}
          title={confirmation.confirmTitle}
          description={confirmation.confirmDescription}
          confirmLabel={confirmation.removeDemo}
          onConfirm={() => remove.mutate()}
        />
        <Button type="button" size="sm" variant="ghost" disabled={remove.isPending} onClick={keep}>{t.keep}</Button>
      </div>
      {remove.isError && !isReauthRequired(remove.error) ? <span role="alert">{t.failed}</span> : null}
    </div>
  )
}
