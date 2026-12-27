import { Link } from '@tanstack/react-router'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'
import { CopyIcon, FilterIcon, PencilIcon, PlayIcon, PlusIcon, Trash2Icon } from 'lucide-react'
import { useState, type FormEvent, type ReactNode } from 'react'

import { PageContainer } from '@/components/PageContainer'
import { TimesIn } from '@/components/TimesIn'
import { PageHeader } from '@/components/PageHeader'
import { DetailsGone, detailsGone, ErrorState } from '@/components/ErrorState'
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription,
  AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { fmt } from '@/lib/format'
import { serializeFilters } from '@/lib/search'
import { mainCohorts } from '@/messages/mainCohorts'
import { pagesReportMisc } from '@/messages/pagesReportMisc'

import {
  useCohortEvaluation, useCohorts, useDeleteCohort, useDuplicateCohort, useSaveCohort,
  type EvaluationSubject,
} from './api'
import { ConditionBuilder } from './ConditionBuilder'
import {
  blankCondition, blankDraft, describeDefinition, draftFromDefinition, toDefinition, type DraftCohort,
} from './conditions'
import { PowerUsersPanel } from './PowerUsersPanel'
import type { Cohort, CohortDefinition } from './types'

const t = mainCohorts

type CohortsPageProps = {
  siteId: number
  orgSlug: string
  siteSlug: string
  canEdit: boolean
  dateRange: { from: string; to: string }
  /** Zone of the project. */
  timeZone: string
  // policy is why cohorts cannot run, or undefined when they can.
  policy?: 'anonymous' | 'profiles_disabled'
  /** Filter and date controls, placed in the page header row. */
  toolbar?: ReactNode
}

type Builder = { id?: number; draft: DraftCohort }

function formatDate(value: string, timeZone: string): string {
  return value ? fmt.dateTime(value, timeZone) : '—'
}

function ResultPanel({ siteId, timeZone, subject, title }: { siteId: number; timeZone: string; subject: EvaluationSubject; title: string }) {
  const evaluation = useCohortEvaluation(siteId, subject)
  return (
    <section aria-labelledby="cohort-result-title" className="flex min-w-0 flex-col gap-3 rounded-lg bg-card p-4">
      <h2 className="text-base font-semibold" id="cohort-result-title">{t.resultTitle}: {title}</h2>
      <div aria-live="polite" role="status">
        {evaluation.isPending || evaluation.isFetching ? (
          <p className="text-sm text-muted-foreground">{t.evaluating}</p>
        ) : detailsGone(evaluation.error) ? <DetailsGone detail={evaluation.error?.message} /> : evaluation.isError ? (
          <p className="text-sm text-destructive" role="alert">{evaluation.error.message}</p>
        ) : (
          <div className="flex flex-col gap-1">
            <p className="text-sm text-muted-foreground">{t.sizeLabel}</p>
            <p className="text-3xl font-semibold tabular-nums">{fmt.number(evaluation.data.size)}{evaluation.data.size_capped ? '+' : ''}</p>
            {evaluation.data.size_capped ? <p className="text-xs text-muted-foreground">{t.sizeCapped(fmt.number(evaluation.data.size))}</p> : null}
            <p className="text-xs text-muted-foreground">{t.windowText(formatDate(evaluation.data.window_from, timeZone), formatDate(evaluation.data.window_to, timeZone))}</p>
            <TimesIn timeZone={timeZone} />
            {evaluation.data.data_available_from ? <p className="text-xs text-muted-foreground">{pagesReportMisc.cohorts.dataFrom(fmt.date(evaluation.data.data_available_from, 'UTC'))}</p> : null}
          </div>
        )}
      </div>
      {evaluation.data && !evaluation.isFetching ? (
        evaluation.data.sample_withheld ? (
          <p className="text-sm text-muted-foreground">{t.sampleWithheld}</p>
        ) : evaluation.data.sample.length === 0 ? (
          <p className="text-sm text-muted-foreground">{t.sampleEmpty}</p>
        ) : (
          <div className="min-w-0 overflow-x-auto" tabIndex={0}>
            <Table aria-label={t.sampleTitle}>
              <TableHeader>
                <TableRow>
                  <TableHead>{t.colExternalId}</TableHead>
                  <TableHead>{t.colLastSeen}</TableHead>
                  <TableHead className="text-end">{t.colSessions}</TableHead>
                  <TableHead className="text-end">{t.colEvents}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {evaluation.data.sample.map((member) => (
                  <TableRow key={member.id}>
                    <TableCell className="font-medium">{member.external_id}</TableCell>
                    <TableCell>{formatDate(member.last_seen_at, timeZone)}</TableCell>
                    <TableCell className="text-end tabular-nums">{member.sessions}</TableCell>
                    <TableCell className="text-end tabular-nums">{member.events}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )
      ) : null}
    </section>
  )
}

function CohortsTab({
  siteId, timeZone, orgSlug, siteSlug, canEdit, seed,
}: Pick<CohortsPageProps, 'siteId' | 'orgSlug' | 'siteSlug' | 'canEdit' | 'timeZone'> & { seed?: DraftCohort }) {
  const cohorts = useCohorts(siteId)
  const save = useSaveCohort(siteId)
  const duplicate = useDuplicateCohort(siteId)
  const remove = useDeleteCohort(siteId)
  const [builder, setBuilder] = useState<Builder | undefined>(() => (seed ? { draft: seed } : undefined))
  const [problems, setProblems] = useState<string[]>([])
  const [subject, setSubject] = useState<{ value: EvaluationSubject; title: string }>()
  const [deleting, setDeleting] = useState<Cohort>()
  const [nonce, setNonce] = useState(0)

  const open = (next: Builder) => {
    setProblems([])
    save.reset()
    setBuilder(next)
  }

  const validate = (): { name: string; definition: CohortDefinition } | undefined => {
    if (!builder) return undefined
    const result = toDefinition(builder.draft)
    const name = builder.draft.name.trim()
    const errors = [...result.errors]
    if (Array.from(name).length < 1 || Array.from(name).length > 80) errors.unshift(t.errors.name)
    setProblems(errors)
    return errors.length === 0 && result.definition ? { name, definition: result.definition } : undefined
  }

  const preview = () => {
    if (!builder) return
    const result = toDefinition(builder.draft)
    setProblems(result.errors)
    if (result.definition) {
      setNonce((value) => value + 1)
      setSubject({ value: { kind: 'draft', definition: result.definition, nonce: nonce + 1 }, title: builder.draft.name.trim() || t.builderTitleNew })
    }
  }

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const valid = validate()
    if (!valid || !builder) return
    try {
      const saved = await save.mutateAsync({ id: builder.id, ...valid })
      setBuilder(undefined)
      setSubject({ value: { kind: 'saved', id: saved.id }, title: saved.name })
    } catch {
      // The mutation error is shown next to the form.
    }
  }

  const confirmDelete = async () => {
    if (!deleting) return
    try {
      await remove.mutateAsync(deleting.id)
      if (subject?.value.kind === 'saved' && subject.value.id === deleting.id) setSubject(undefined)
      setDeleting(undefined)
    } catch {
      // The mutation error remains visible in the dialog.
    }
  }

  return (
    <div className="flex min-w-0 flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-sm text-muted-foreground">{t.description}</p>
        {canEdit && !builder ? (
          <Button className="max-md:h-11" type="button" onClick={() => open({ draft: blankDraft() })}>
            <PlusIcon data-icon="inline-start" />
            {t.newCohort}
          </Button>
        ) : null}
      </div>

      {builder ? (
        <form aria-labelledby="cohort-builder-title" className="flex min-w-0 flex-col gap-4 rounded-lg bg-card p-4" noValidate onSubmit={submit}>
          <h2 className="text-base font-semibold" id="cohort-builder-title">{builder.id ? t.builderTitleEdit : t.builderTitleNew}</h2>
          <ConditionBuilder draft={builder.draft} onChange={(draft) => setBuilder({ ...builder, draft })} />
          {problems.length > 0 || save.error ? (
            <ul className="list-disc ps-5 text-sm text-destructive" role="alert">
              {problems.map((problem) => <li key={problem}>{problem}</li>)}
              {save.error ? <li>{save.error.message}</li> : null}
            </ul>
          ) : null}
          <div className="flex flex-wrap gap-2">
            <Button className="max-md:h-11" type="button" variant="outline" onClick={preview}>
              <PlayIcon data-icon="inline-start" />
              {t.previewSize}
            </Button>
            <Button className="max-md:h-11" disabled={save.isPending} type="submit">{save.isPending ? t.saving : t.save}</Button>
            <Button className="max-md:h-11" type="button" variant="ghost" onClick={() => { setBuilder(undefined); setProblems([]) }}>{t.cancel}</Button>
          </div>
        </form>
      ) : null}

      {subject ? <ResultPanel siteId={siteId} timeZone={timeZone} subject={subject.value} title={subject.title} /> : null}

      {cohorts.isError ? (
        <ErrorState level="page" detail={cohorts.error.message} error={cohorts.error} onRetry={() => void cohorts.refetch()} />
      ) : cohorts.isPending ? (
        <div aria-label={t.loading} className="flex flex-col gap-3">
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-24 w-full" />
        </div>
      ) : cohorts.data.length === 0 ? (
        builder ? null : <FeatureEmptyState kind="cohorts" noAction={!canEdit} onAction={() => open({ draft: blankDraft() })} />
      ) : (
        <div className="min-w-0 overflow-x-auto rounded-lg bg-card" tabIndex={0}>
          <Table aria-label={t.title}>
            <TableHeader>
              <TableRow>
                <TableHead>{t.colName}</TableHead>
                <TableHead className="hidden sm:table-cell">{t.colWindow}</TableHead>
                <TableHead>{t.colDefinition}</TableHead>
                <TableHead>{t.colActions}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {cohorts.data.map((cohort) => (
                <TableRow key={cohort.id}>
                  <TableCell className="min-w-24 whitespace-normal font-medium">{cohort.name}</TableCell>
                  <TableCell className="hidden whitespace-nowrap sm:table-cell">{t.windowValue(cohort.definition.window_days)}</TableCell>
                  <TableCell className="max-w-md whitespace-normal text-sm text-muted-foreground">{describeDefinition(cohort.definition)}</TableCell>
                  <TableCell className="max-w-48 sm:max-w-none">
                    <div className="flex flex-wrap gap-1">
                      <Button aria-label={t.actionEvaluate(cohort.name)} className="max-md:h-11" type="button" variant="outline" onClick={() => setSubject({ value: { kind: 'saved', id: cohort.id }, title: cohort.name })}>
                        <PlayIcon data-icon="inline-start" />
                        {t.evaluate}
                      </Button>
                      <Button asChild aria-label={t.actionFilter(cohort.name)} className="max-md:h-11" variant="outline">
                        <Link
                          params={{ org: orgSlug, site: siteSlug }}
                          search={{ period: '30d', compare: 'off', f: serializeFilters([{ dimension: 'cohort', operator: 'is', values: [String(cohort.id)] }]), metric: 'visitors', include_imported: false }}
                          to="/app/$org/$site"
                        >
                          <FilterIcon data-icon="inline-start" />
                          {t.useAsFilter}
                        </Link>
                      </Button>
                      {canEdit ? <>
                        <Button aria-label={t.actionEdit(cohort.name)} className="max-md:size-11" size="icon" type="button" variant="ghost" onClick={() => open({ id: cohort.id, draft: draftFromDefinition(cohort.name, cohort.definition) })}>
                          <PencilIcon />
                        </Button>
                        <Button aria-label={t.actionDuplicate(cohort.name)} className="max-md:size-11" disabled={duplicate.isPending} size="icon" type="button" variant="ghost" onClick={() => duplicate.mutate(cohort.id)}>
                          <CopyIcon />
                        </Button>
                        <Button aria-label={t.actionDelete(cohort.name)} className="max-md:size-11" size="icon" type="button" variant="ghost" onClick={() => setDeleting(cohort)}>
                          <Trash2Icon />
                        </Button>
                      </> : null}
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {duplicate.isError ? <p className="text-sm text-destructive" role="alert">{duplicate.error.message}</p> : null}

      <AlertDialog open={Boolean(deleting)} onOpenChange={(openState) => !openState && setDeleting(undefined)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t.deleteTitle}</AlertDialogTitle>
            <AlertDialogDescription>{t.deleteBody(deleting?.name ?? '')}</AlertDialogDescription>
          </AlertDialogHeader>
          {remove.isError ? <p role="alert">{remove.error.message}</p> : null}
          <AlertDialogFooter>
            <AlertDialogCancel>{t.cancel}</AlertDialogCancel>
            <AlertDialogAction disabled={remove.isPending} variant="destructive" onClick={(event) => { event.preventDefault(); void confirmDelete() }}>
              {remove.isPending ? t.deleting : t.deleteConfirm}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  )
}

export function CohortsPage({ siteId, orgSlug, siteSlug, canEdit, dateRange, timeZone, policy, toolbar }: CohortsPageProps) {
  const [tab, setTab] = useState<'cohorts' | 'power'>('cohorts')
  const [seed, setSeed] = useState<DraftCohort>()

  if (policy) {
    return (
      <PageContainer>
        <PageHeader title={<span id="cohorts-unavailable">{policy === 'anonymous' ? t.anonymousTitle : t.profilesOffTitle}</span>} />
        <section aria-labelledby="cohorts-unavailable" className="flex max-w-2xl flex-col items-start gap-3" role="status">
          <p className="text-sm leading-relaxed text-muted-foreground">{policy === 'anonymous' ? t.anonymousBody : t.profilesOffBody}</p>
        </section>
      </PageContainer>
    )
  }

  return (
    <PageContainer>
      <PageHeader title={t.title} actions={toolbar} />
      <Tabs value={tab} onValueChange={(value) => { setSeed(undefined); setTab(value as 'cohorts' | 'power') }}>
        <TabsList aria-label={t.title}>
          <TabsTrigger className="h-9 px-4 md:h-7" value="cohorts">{t.tabCohorts}</TabsTrigger>
          <TabsTrigger className="h-9 px-4 md:h-7" value="power">{t.tabPower}</TabsTrigger>
        </TabsList>
        <TabsContent className="mt-4" value="cohorts">
          <CohortsTab canEdit={canEdit} orgSlug={orgSlug} seed={seed} siteId={siteId} siteSlug={siteSlug} timeZone={timeZone} />
        </TabsContent>
        <TabsContent className="mt-4" value="power">
          <PowerUsersPanel
            canEdit={canEdit}
            dateRange={dateRange}
            siteId={siteId}
            timeZone={timeZone}
            onSaveAsCohort={(metric, min) => {
              const draft = blankDraft()
              draft.conditions = [{ ...blankCondition('activity'), metric, minCount: String(min) }]
              draft.windowDays = String(Math.min(90, Math.max(1, daysBetween(dateRange))))
              setSeed(draft)
              setTab('cohorts')
            }}
          />
        </TabsContent>
      </Tabs>
    </PageContainer>
  )
}

function daysBetween(range: { from: string; to: string }): number {
  const from = Date.parse(`${range.from}T00:00:00Z`)
  const to = Date.parse(`${range.to}T00:00:00Z`)
  return Number.isFinite(from) && Number.isFinite(to) ? Math.round((to - from) / 86_400_000) + 1 : 30
}
