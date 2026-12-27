import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { PlusIcon, Trash2Icon } from 'lucide-react'

import { ConfirmDangerDialog } from '@/components/ConfirmDangerDialog'
import { ErrorState } from '@/components/ErrorState'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'

import { useCreateFunnel, useDeleteFunnel, useFunnelResult, useFunnels, useUpdateFunnel } from './api'
import { FunnelBuilder } from './FunnelBuilder'
import { FunnelChart } from './FunnelChart'
import type { FunnelCountBy, FunnelStep, FunnelWindow } from './types'
import { mainJourneys } from '@/messages/mainJourneys'
import { pagesReportGoals } from '@/messages/pagesReportGoals'
import { pagesReportFunnels } from '@/messages/pagesReportFunnels'

type FunnelsPageProps = {
  siteId: number
  /** Needed for the picker of already-seen pages and events. */
  orgId?: number
  dateRange: { from: string; to: string }
  funnelId?: number | 'new'
  onSelect?: (id: number | 'new') => void
  /** App project: installs instead of visitors. */
  app?: boolean
  /** Date control, placed in the page header row. */
  toolbar?: ReactNode
  /** False for a viewer, who can look at a funnel but not save one. */
  canEdit?: boolean
}

export function FunnelsPage({ siteId, orgId, dateRange, funnelId, onSelect, app = false, toolbar, canEdit = true }: FunnelsPageProps) {
  const funnels = useFunnels(siteId)
  const create = useCreateFunnel(siteId)
  const update = useUpdateFunnel(siteId)
  const remove = useDeleteFunnel(siteId)
  const [name, setName] = useState('')
  const [choice, setChoice] = useState<number | 'new'>()
  const [editing, setEditing] = useState(false)
  const [initialSteps, setInitialSteps] = useState<FunnelStep[]>()
  const requested = choice ?? funnelId
  const selected = requested === undefined ? funnels.data?.[0] : funnels.data?.find((funnel) => funnel.id === requested)
  const selectedId = typeof requested === 'number' ? requested : selected?.id
  const missing = selectedId !== undefined && funnels.data !== undefined && !selected
  const showBuilder = editing || requested === 'new'
  if (requested === undefined && funnels.data?.length === 0) setChoice('new')
  // Changes when the person opens another funnel, not when a new one gets its id: the builder and the focus stay.
  const [draft, setDraft] = useState(0)
  const openDraft = useRef(0)
  const [previewSteps, setPreviewSteps] = useState<FunnelStep[]>([])
  const [countBy, setCountBy] = useState<FunnelCountBy>('sessions')
  const [window, setWindow] = useState<FunnelWindow>('session')
  const steps = previewSteps.length > 0 ? previewSteps : selected?.steps ?? []
  const result = useFunnelResult(siteId, dateRange, steps, countBy, window)

  useEffect(() => {
    if (editing && draft > 0) document.getElementById(canEdit ? 'funnel-name' : 'funnel-step-0')?.focus()
  }, [editing, draft, canEdit])

  // A save can finish after leaving this project.
  useLayoutEffect(() => {
    openDraft.current = draft
    return () => { openDraft.current = -1 }
  }, [draft])

  const previousId = useRef(funnelId)
  useLayoutEffect(() => {
    if (previousId.current === funnelId) return
    previousId.current = funnelId
    if (choice !== funnelId) open(funnelId, funnelId === 'new')
  }, [funnelId, choice])

  function open(id?: number | 'new', edit = false) {
    setChoice(id)
    setEditing(edit)
    setInitialSteps(edit && id !== 'new' ? selected?.steps : undefined)
    setPreviewSteps([])
    setDraft((current) => current + 1)
    setName(edit && id !== 'new' ? selected?.name ?? '' : '')
  }

  function newFunnel() {
    open('new', true)
    onSelect?.('new')
  }

  return (
    <PageContainer>
      <PageHeader title={pagesReportFunnels.page.title} description={app ? pagesReportFunnels.page.descriptionApp : pagesReportFunnels.page.description} actions={toolbar} />
      <div className="grid min-w-0 grid-cols-1 gap-6 xl:grid-cols-[minmax(18rem,0.8fr)_minmax(0,1.5fr)]">
        <section className="flex min-w-0 flex-col gap-4 rounded-lg bg-card p-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h2 className="font-medium">{pagesReportFunnels.page.saved}</h2>
            {canEdit && funnels.data?.length ? (
              <Button size="sm" type="button" variant="outline" className="max-sm:min-h-11" onClick={newFunnel}>
                <PlusIcon data-icon="inline-start" />
                {pagesReportFunnels.page.create}
              </Button>
            ) : null}
          </div>
          {funnels.data?.length ? (
            <ul className="flex flex-col gap-1">
              {funnels.data.map((funnel) => (
                <li key={funnel.id} className="flex items-center gap-1">
                  <Button
                    aria-pressed={funnel.id === selected?.id}
                    className="min-w-0 flex-1 justify-start max-sm:min-h-11"
                    type="button"
                    variant={funnel.id === selected?.id ? 'secondary' : 'ghost'}
                    onClick={() => {
                      open(funnel.id)
                      onSelect?.(funnel.id)
                    }}
                  >
                    <span className="truncate">{funnel.name}</span>
                  </Button>
                  {canEdit ? <ConfirmDangerDialog
                    trigger={<Button size="icon-sm" type="button" variant="ghost" className="max-sm:size-11" aria-label={pagesReportFunnels.page.deleteNamed(funnel.name)}><Trash2Icon /></Button>}
                    title={pagesReportFunnels.page.deleteTitle(funnel.name)}
                    description={pagesReportFunnels.page.deleteBody}
                    confirmLabel={pagesReportFunnels.page.deleteConfirm}
                    onConfirm={async () => {
                      await remove.mutateAsync(funnel.id)
                      if (funnel.id === selectedId) open()
                    }}
                  /> : null}
                </li>
              ))}
            </ul>
          ) : funnels.isError ? (
            <ErrorState detail={funnels.error.message} error={funnels.error} onRetry={() => void funnels.refetch()} />
          ) : funnels.isPending ? (
            <p className="text-sm text-muted-foreground" role="status">{pagesReportFunnels.page.loading}</p>
          ) : <FeatureEmptyState kind="funnels" noAction={!canEdit} onAction={() => {
            if (missing) newFunnel()
            else document.getElementById('funnel-name')?.focus()
          }} />}
        </section>
        <section className="flex min-w-0 flex-col gap-5 rounded-lg bg-card p-4">
          {missing ? <p role="status">{pagesReportFunnels.page.missing}</p> : null}
          {selected && !showBuilder ? (
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h2 className="min-w-0 font-medium wrap-anywhere"><bdi>{selected.name}</bdi></h2>
              <Button type="button" variant="outline" size="sm" className="max-sm:min-h-11" onClick={() => open(selected.id, true)}>
                {canEdit ? pagesReportGoals.page.edit : mainJourneys.steps}
              </Button>
            </div>
          ) : null}
          {result.isError ? <ErrorState detail={result.error.message} error={result.error} onRetry={() => void result.refetch()} /> : null}
          {result.data && !result.isError ? (
            <FunnelChart
              countLabel={result.data.count_by === 'visitors' ? (app ? 'Installs' : 'Visitors') : 'Sessions'}
              steps={result.data.steps.map((step, index) => ({
                label: steps[index]?.value ?? pagesReportFunnels.page.stepFallback(step.step),
                count: step.count,
              }))}
            />
          ) : null}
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
          {showBuilder ? <>
            {canEdit ? <Field>
              <FieldLabel htmlFor="funnel-name">{pagesReportFunnels.page.name}</FieldLabel>
              <Input id="funnel-name" value={name} onChange={(event) => setName(event.target.value)} />
            </Field> : null}
            <FunnelBuilder
              key={draft}
              initialSteps={initialSteps}
              suggest={orgId === undefined ? undefined : { siteId, orgId, dateRange }}
              disabled={missing}
              pending={create.isPending || update.isPending}
              saveLabel={!canEdit ? pagesReportFunnels.page.showResult : selectedId === undefined ? undefined : pagesReportFunnels.builder.saveChanges}
              onSubmit={async (nextSteps) => {
                if (missing) return
                setPreviewSteps(nextSteps)
                if (!canEdit) return
                const input = { name: name.trim() || pagesReportFunnels.page.untitled, steps: nextSteps }
                // From here on saving changes this funnel; "New funnel" starts another one.
                if (selectedId !== undefined) await update.mutateAsync({ id: selectedId, ...input })
                else {
                  const saved = await create.mutateAsync(input)
                  // Another funnel was opened while this one was saved: stay there.
                  if (openDraft.current === draft) {
                    setChoice(saved.id)
                    setEditing(true)
                    onSelect?.(saved.id)
                  }
                }
              }}
            />
          </> : null}
        </section>
      </div>
    </PageContainer>
  )
}
