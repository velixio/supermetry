import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'

import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { getDeletedOrganizations, restoreOrganization, type DeletedOrganization } from './api'
import { activeLocale } from '@/lib/i18n/intl'
import { pagesReportLifecycle } from '@/messages/pagesReportLifecycle'

function localDate(value: string): string {
  return new Intl.DateTimeFormat(activeLocale(), { dateStyle: 'medium' }).format(new Date(value))
}

function restoreError(error: unknown): string {
  const code = error instanceof Error ? error.message : ''
  if (code === 'not_restorable') return pagesReportLifecycle.restore.notRestorable
  if (code === 'site_limit') return pagesReportLifecycle.restore.siteLimit
  return pagesReportLifecycle.deletedOrgs.failed
}

export function DeletedOrgsList({
  navigate,
}: {
  navigate: (path: string) => void
}) {
  const queryClient = useQueryClient()
  const deleted = useQuery({
    queryKey: ['lifecycle', 'deleted-organizations'],
    queryFn: getDeletedOrganizations,
  })
  const restore = useMutation({
    mutationFn: (organization: DeletedOrganization) => restoreOrganization(organization.id).then(() => organization),
    onSuccess: async (organization) => {
      toast.success(pagesReportLifecycle.deletedOrgs.restored)
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['lifecycle', 'deleted-organizations'] }),
        queryClient.invalidateQueries({ queryKey: ['me'] }),
      ])
      navigate(`/app/${organization.slug}/settings`)
    },
  })

  return (
    <Card>
      <CardHeader>
        <CardTitle>{pagesReportLifecycle.deletedOrgs.title}</CardTitle>
        <CardDescription>{pagesReportLifecycle.deletedOrgs.description}</CardDescription>
      </CardHeader>
      <CardContent>
        {restore.error ? <p role="alert" className="mb-3 text-sm text-destructive">{restoreError(restore.error)}</p> : null}
        {deleted.data?.length ? (
          <ul className="flex flex-col gap-4">
            {deleted.data.map((organization) => (
              <li key={organization.id} className="flex flex-wrap items-center justify-between gap-3">
                <div className="min-w-0">
                  <p className="truncate text-sm font-medium">{organization.name}</p>
                  <p className="text-sm text-muted-foreground">{pagesReportLifecycle.restore.deletesOn(localDate(organization.purge_at))}</p>
                  {organization.sites.length ? (
                    <p className="truncate text-xs text-muted-foreground">{pagesReportLifecycle.deletedOrgs.projects(organization.sites.join(', '))}</p>
                  ) : null}
                </div>
                <Button
                  size="sm"
                  variant="outline"
                  aria-label={pagesReportLifecycle.restore.restoreNamed(organization.name)}
                  disabled={restore.isPending}
                  onClick={() => restore.mutate(organization)}
                >
                  {pagesReportLifecycle.restore.restore}
                </Button>
              </li>
            ))}
          </ul>
        ) : (
          <p className="text-sm text-muted-foreground">{pagesReportLifecycle.deletedOrgs.empty}</p>
        )}
      </CardContent>
    </Card>
  )
}
