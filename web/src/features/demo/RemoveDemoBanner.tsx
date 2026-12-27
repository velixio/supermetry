import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'

import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { deleteSite } from '@/features/sites/api'
import type { Membership, Site } from '@/lib/me'
import { isReauthRequired } from '@/lib/reauth'
import { useReauth } from '@/lib/useReauth'
import { pagesSiteSites } from '@/messages/pagesSiteSites'

function storageKey(orgId: number, publicId: string): string {
  return `supermetry:demo-banner:${orgId}:${publicId}`
}

function keptDemo(orgId: number, publicId: string): boolean {
  try {
    return localStorage.getItem(storageKey(orgId, publicId)) === 'keep'
  } catch {
    return false
  }
}

export function RemoveDemoBanner({
  currentSite,
  membership,
}: {
  currentSite?: Site
  membership: Membership
}) {
  const t = pagesSiteSites.demo.removeBanner
  const demo = membership.sites.find((site) => site.is_demo)
  const hasRealSite = membership.sites.some((site) => !site.is_demo)
  const [hidden, setHidden] = useState(() => demo ? keptDemo(membership.org.id, demo.public_id ?? String(demo.id)) : false)
  const queryClient = useQueryClient()
  const { withReauth, reauthDialog } = useReauth()
  const remove = useMutation({
    mutationFn: () => withReauth(() => deleteSite(demo!.id, membership.org.id)),
    onSuccess: async () => {
      setHidden(true)
      await queryClient.invalidateQueries({ queryKey: ['me'] })
    },
  })

  if (!demo || !hasRealSite || !currentSite || currentSite.is_demo || hidden) return null

  function keep() {
    setHidden(true)
    try {
      localStorage.setItem(storageKey(membership.org.id, demo!.public_id ?? String(demo!.id)), 'keep')
    } catch {
      // Storage can be unavailable in privacy modes; the in-memory choice still applies.
    }
  }

  return (
    <Alert className="mb-4">
      {reauthDialog}
      <AlertTitle>{t.title}</AlertTitle>
      <AlertDescription className="flex flex-wrap items-center justify-between gap-3">
        <span>{t.description}</span>
        <div className="flex gap-2">
          <Button type="button" size="sm" variant="destructive" disabled={remove.isPending} onClick={() => remove.mutate()}>
            {remove.isPending ? t.removing : t.remove}
          </Button>
          <Button type="button" size="sm" variant="outline" disabled={remove.isPending} onClick={keep}>{t.keep}</Button>
        </div>
        {remove.isError && !isReauthRequired(remove.error) ? <span role="alert">{t.failed}</span> : null}
      </AlertDescription>
    </Alert>
  )
}
