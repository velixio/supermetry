import { useEffect, useState } from 'react'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'

import { useCreateFunnel, useFunnelResult, useFunnels, useUpdateFunnel } from './api'
import { FunnelBuilder } from './FunnelBuilder'
import { FunnelChart } from './FunnelChart'
import type { FunnelCountBy, FunnelStep, FunnelWindow } from './types'
import { pagesReportFunnels } from '@/messages/pagesReportFunnels'

type FunnelsPageProps = {
  siteId: number
  /** Needed for the picker of already-seen pages and events. */
  orgId?: number
  dateRange: { from: string; to: string }
  funnelId?: number
  /** App project: installs instead of visitors. */
  app?: boolean
}

export function FunnelsPage({ siteId, orgId, dateRange, funnelId, app = false }: FunnelsPageProps) {
  const funnels = useFunnels(siteId)
  const create = useCreateFunnel(siteId)
  const update = useUpdateFunnel(siteId)
  const [name, setName] = useState('')
  const [selectedId, setSelectedId] = useState(funnelId)
  const selected = funnels.data?.find((funnel) => funnel.id === selectedId)
  const [previewSteps, setPreviewSteps] = useState<FunnelStep[]>([])
  const [countBy, setCountBy] = useState<FunnelCountBy>('sessions')
  const [window, setWindow] = useState<FunnelWindow>('session')
  const steps = previewSteps.length > 0 ? previewSteps : selected?.steps ?? []
  const result = useFunnelResult(siteId, dateRange, steps, countBy, window)

  useEffect(() => {
    if (selected) setName(selected.name)
  }, [selected])

  return (
    <PageContainer>
      <PageHeader title={pagesReportFunnels.page.title} description={app ? pagesReportFunnels.page.descriptionApp : pagesReportFunnels.page.description} />
      <div className="grid min-w-0 gap-6 xl:grid-cols-[minmax(18rem,0.8fr)_minmax(0,1.5fr)]">
        <section className="flex flex-col gap-4 rounded-lg bg-card p-4">
          <h2 className="font-medium">{pagesReportFunnels.page.saved}</h2>
          {funnels.data?.length ? (
            <ul className="flex flex-col gap-1">
              {funnels.data.map((funnel) => (
                <li key={funnel.id}>
                  <Button
                    className="w-full justify-start"
                    type="button"
                    variant={funnel.id === selected?.id ? 'secondary' : 'ghost'}
                    onClick={() => {
                      setSelectedId(funnel.id)
                      setPreviewSteps([])
                    }}
                  >
                    {funnel.name}
                  </Button>
                </li>
              ))}
            </ul>
          ) : funnels.isPending ? <p className="text-sm text-muted-foreground" role="status">{pagesReportFunnels.page.loading}</p> : <FeatureEmptyState kind="funnels" onAction={() => document.getElementById('funnel-name')?.focus()} />}
        </section>
        <section className="flex min-w-0 flex-col gap-5 rounded-lg bg-card p-4">
          <Field>
            <FieldLabel htmlFor="funnel-count-by">{pagesReportFunnels.page.countBy}</FieldLabel>
            <Select value={countBy} onValueChange={(value) => setCountBy(value as FunnelCountBy)}>
              <SelectTrigger id="funnel-count-by" aria-label={pagesReportFunnels.page.countBy}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  <SelectItem value="sessions">{pagesReportFunnels.page.sessions}</SelectItem>
                  <SelectItem value="visitors">{app ? pagesReportFunnels.page.installs : pagesReportFunnels.page.visitors}</SelectItem>
                </SelectGroup>
              </SelectContent>
            </Select>
            <FieldDescription>
              {pagesReportFunnels.page.countByHelp}
            </FieldDescription>
          </Field>
          <Field>
            <FieldLabel htmlFor="funnel-window">{pagesReportFunnels.page.window}</FieldLabel>
            <Select value={window} onValueChange={(value) => setWindow(value as FunnelWindow)}>
              <SelectTrigger id="funnel-window" aria-label={pagesReportFunnels.page.window}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  <SelectItem value="session">{pagesReportFunnels.page.windows.session}</SelectItem>
                  <SelectItem value="1h">{pagesReportFunnels.page.windows.hour}</SelectItem>
                  <SelectItem value="24h">{pagesReportFunnels.page.windows.day}</SelectItem>
                  <SelectItem value="7d">{pagesReportFunnels.page.windows.week}</SelectItem>
                </SelectGroup>
              </SelectContent>
            </Select>
          </Field>
          <Field>
            <FieldLabel htmlFor="funnel-name">{pagesReportFunnels.page.name}</FieldLabel>
            <Input id="funnel-name" value={name} onChange={(event) => setName(event.target.value)} />
          </Field>
          <FunnelBuilder
            key={selected?.id ?? 'new'}
            initialSteps={selected?.steps}
            suggest={orgId === undefined ? undefined : { siteId, orgId, dateRange }}
            pending={create.isPending || update.isPending}
            onSubmit={async (nextSteps) => {
              setPreviewSteps(nextSteps)
              const input = { name: name.trim() || pagesReportFunnels.page.untitled, steps: nextSteps }
              if (selected) await update.mutateAsync({ id: selected.id, ...input })
              else await create.mutateAsync(input)
            }}
          />
          {result.data ? (
            <FunnelChart
              countLabel={result.data.count_by === 'visitors' ? (app ? 'Installs' : 'Visitors') : 'Sessions'}
              steps={result.data.steps.map((step, index) => ({
                label: steps[index]?.value ?? pagesReportFunnels.page.stepFallback(step.step),
                count: step.count,
              }))}
            />
          ) : null}
        </section>
      </div>
    </PageContainer>
  )
}
