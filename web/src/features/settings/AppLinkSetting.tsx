import { pagesSettingsApp } from '@/messages/pagesSettingsApp'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import { ActionSelect } from '@/components/ActionSelect'
import { Field, FieldDescription, FieldError, FieldLabel } from '@/components/ui/field'
import { privateRequest } from '@/features/settings/privateApi'

type AppLink = { app_site_id: number | null }
type SiteRow = { id: number; name: string; kind?: string }

/** Lets a web site forward the diagnostic reports it receives to an app project of the same organization. */
export function AppLinkSetting({ orgId, siteId }: { orgId: number; siteId: number }) {
  const client = useQueryClient()
  const base = `/api/private/sites/${siteId}/app-link`
  const sites = useQuery({
    queryKey: ['org-sites', orgId],
    queryFn: () => privateRequest<{ data: SiteRow[] }>('GET', '/api/private/sites?limit=100', { orgId }),
  })
  const link = useQuery({ queryKey: ['app-link', siteId], queryFn: () => privateRequest<AppLink>('GET', base, { orgId }) })
  const save = useMutation({
    mutationFn: (appSiteId: number | null) => privateRequest<AppLink>('PUT', base, { orgId, body: { app_site_id: appSiteId } }),
    onSuccess: (value) => client.setQueryData(['app-link', siteId], value),
  })

  const apps = (sites.data?.data ?? []).filter((site) => site.kind === 'app')
  const current = link.data?.app_site_id ?? null
  if (link.isPending || sites.isPending || (apps.length === 0 && current === null)) return null

  return (
    <Field>
      <FieldLabel htmlFor="app-link">{pagesSettingsApp.appLink.label}</FieldLabel>
      <ActionSelect
        id="app-link"
        label={pagesSettingsApp.appLink.label}
        value={String(current ?? 'none')}
        busy={save.isPending}
        options={[{ value: 'none', label: pagesSettingsApp.appLink.none }, ...apps.map((app) => ({ value: String(app.id), label: app.name }))]}
        onChoose={(value) => save.mutate(value === 'none' ? null : Number(value))}
      />
      <FieldDescription>
        {pagesSettingsApp.appLink.description}
      </FieldDescription>
      {save.error ? <FieldError>{save.error.message}</FieldError> : null}
    </Field>
  )
}
