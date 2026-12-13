import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'

import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { getDeletedSites, restoreSite } from './api'
import { activeLocale } from '@/lib/i18n/intl'
import { pagesReportLifecycle } from '@/messages/pagesReportLifecycle'

function localDate(value: string): string {
  return new Intl.DateTimeFormat(activeLocale(), { dateStyle: 'medium' }).format(new Date(value))
}

function restoreError(error: unknown): string {
  const code = error instanceof Error ? error.message : ''
  if (code === 'not_restorable') return pagesReportLifecycle.restore.notRestorable
  if (code === 'site_limit') return pagesReportLifecycle.restore.siteLimit
  return pagesReportLifecycle.deletedSites.failed
}

export function DeletedSitesSection({
  orgId,
  refreshKey = '',
}: {
  orgId?: number
  refreshKey?: string
}) {
  const queryClient = useQueryClient()
  const deleted = useQuery({
    queryKey: ['lifecycle', 'deleted-sites', orgId, refreshKey],
    queryFn: () => getDeletedSites(orgId!),
    enabled: orgId !== undefined,
  })
  const restore = useMutation({
    mutationFn: (siteId: number) => restoreSite(siteId, orgId!),
    onSuccess: async () => {
      toast.success(pagesReportLifecycle.deletedSites.restored)
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['lifecycle', 'deleted-sites', orgId] }),
        queryClient.invalidateQueries({ queryKey: ['me'] }),
      ])
    },
  })

  if (!orgId || !deleted.data?.length) return null

  return (
    <Card>
      <CardHeader>
        <CardTitle>{pagesReportLifecycle.deletedSites.title}</CardTitle>
        <CardDescription>{pagesReportLifecycle.deletedSites.description}</CardDescription>
      </CardHeader>
      <CardContent>
        {restore.error ? <p role="alert" className="mb-3 text-sm text-destructive">{restoreError(restore.error)}</p> : null}
        <ul className="flex flex-col gap-3">
          {deleted.data.map((site) => (
            <li key={site.id} className="flex flex-wrap items-center justify-between gap-3">
              <div className="min-w-0">
                <p className="truncate text-sm font-medium">{site.name}</p>
                <p className="text-sm text-muted-foreground">{pagesReportLifecycle.restore.deletesOn(localDate(site.purge_at))}</p>
              </div>
              <Button
                size="sm"
                variant="outline"
                aria-label={pagesReportLifecycle.restore.restoreNamed(site.name)}
                disabled={restore.isPending}
                onClick={() => restore.mutate(site.id)}
              >
                {pagesReportLifecycle.restore.restore}
              </Button>
            </li>
          ))}
        </ul>
      </CardContent>
    </Card>
  )
}
