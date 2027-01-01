import { pagesSettingsImports } from '@/messages/pagesSettingsImports'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { useReauth } from '@/lib/useReauth'
import { useCapability } from '@/lib/authorization'
import { useState, type FormEvent } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { DownloadIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { importKeys, importsApi, pollWhileInFlight, type SiteImport as WizardImport } from '@/features/imports/api'
import { ImportHistory } from '@/features/imports/ImportHistory'
import { ImportWizard, type WizardSearch } from '@/features/imports/ImportWizard'
import { projectToday } from '@/features/imports/draft'
import { SwitchOverPanel } from '@/features/imports/SwitchOverPanel'

import { downloadSiteExport } from './privateApi'

export type SiteImport = WizardImport

export function importPollInterval(imports: Array<{ status: string }>): 2_000 | false {
  return imports.some((item) => pollWhileInFlight(item) !== false) ? 2_000 : false
}

function Surface({
  title,
  description,
  children,
}: {
  title: string
  description: string
  children: React.ReactNode
}) {
  return (
    <section className="flex flex-col gap-4 rounded-lg bg-card p-4 md:p-5 text-card-foreground">
      <header className="flex flex-col gap-1">
        <h2 className="font-semibold">{title}</h2>
        <p className="text-sm text-muted-foreground">{description}</p>
      </header>
      {children}
    </section>
  )
}

type PageProps = {
  siteId: number
  orgId: number
  /** Zone of the project. */
  timezone: string
  /** The server lets only owners and admins see and change imports. */
  canImport: boolean
  search?: WizardSearch
  onSearchChange?: (patch: WizardSearch) => void
}

export function ImportsExportPage({ siteId, orgId, timezone, canImport, search, onSearchChange }: PageProps) {
  const { withReauth, reauthDialog } = useReauth()
  const canExport = useCapability('data.export')
  const [reviewTarget, setReviewTarget] = useState<SiteImport>()
  const imports = useQuery({
    queryKey: importKeys.list(siteId),
    queryFn: () => importsApi.list(siteId, orgId),
    enabled: canImport,
    refetchInterval: (query) => importPollInterval(query.state.data ?? []),
  })
  const exportData = useMutation({
    mutationFn: ({ from, to }: { from: string; to: string }) =>
      withReauth(() => downloadSiteExport(siteId, orgId, from, to)),
  })

  function submitExport(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!canExport) return
    const data = new FormData(event.currentTarget)
    exportData.mutate({
      from: String(data.get('from') ?? ''),
      to: String(data.get('to') ?? ''),
    })
  }

  return (
    <PageContainer width="narrow">
      <PageHeader title={pagesSettingsImports.page.title} description={pagesSettingsImports.page.description} />

      {canImport ? <>
      <ImportWizard siteId={siteId} orgId={orgId} timezone={timezone} search={search} onSearchChange={onSearchChange} reviewTarget={reviewTarget} />
      <div className="rounded-lg bg-card p-4 text-card-foreground md:p-5">
        <ImportHistory siteId={siteId} orgId={orgId} items={imports.data} loading={imports.isLoading} onReview={setReviewTarget} />
      </div>
      <div className="rounded-lg bg-card p-4 text-card-foreground md:p-5">
        <SwitchOverPanel siteId={siteId} orgId={orgId} timezone={timezone} />
      </div>
      </> : <p className="text-sm text-muted-foreground">{pagesSettingsImports.page.onlyManagers}</p>}

      {canExport ? <Surface title={pagesSettingsImports.export.title} description={pagesSettingsImports.export.description}>
        <form className="flex flex-col gap-5" onSubmit={submitExport}>
          <p className="text-sm text-muted-foreground">{pagesSettingsImports.export.events}</p>
          <FieldGroup className="sm:flex-row">
            <Field>
              <FieldLabel htmlFor="export-from">{pagesSettingsImports.export.from}</FieldLabel>
              <Input id="export-from" name="from" type="date" required defaultValue={projectToday(timezone)} />
            </Field>
            <Field>
              <FieldLabel htmlFor="export-to">{pagesSettingsImports.export.to}</FieldLabel>
              <Input id="export-to" name="to" type="date" required defaultValue={projectToday(timezone)} />
            </Field>
          </FieldGroup>
          <Button className="self-start" disabled={exportData.isPending} type="submit">
            <DownloadIcon data-icon="inline-start" />
            {pagesSettingsImports.export.download}
          </Button>
          {exportData.error ? <p role="alert" className="text-sm text-destructive">{exportData.error.message}</p> : null}
        </form>
      </Surface> : null}
      {reauthDialog}
    </PageContainer>
  )
}
