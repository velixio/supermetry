import { PlusIcon } from 'lucide-react'
import { useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { ConfirmDangerDialog } from '@/components/ConfirmDangerDialog'
import { Button } from '@/components/ui/button'
import { fmt } from '@/lib/format'
import { useStats, type StatsQuery } from '@/lib/stats'

import { useDeleteGoal, useGoals, useSaveGoal } from './api'
import { GoalEditor } from './GoalEditor'
import type { Goal } from './types'
import { activeLocale } from '@/lib/i18n/intl'
import { pagesReportGoals } from '@/messages/pagesReportGoals'

type GoalsPageProps = {
  siteId: number
  /** Needed for the picker of already-seen pages and events. */
  orgId?: number
  dateRange: { from: string; to: string }
  timezone?: string
  revenueCurrency?: string
  revenueCurrencyState?: 'unconfigured' | 'configured' | 'conflict'
  /** Date control, placed in the page header row. */
  toolbar?: ReactNode
  /** False for a viewer, who sees the goals but cannot change them. */
  canEdit?: boolean
}

export function GoalsPage({ siteId, orgId, dateRange, timezone = 'UTC', revenueCurrency, revenueCurrencyState, toolbar, canEdit = true }: GoalsPageProps) {
  const goals = useGoals(siteId)
  const save = useSaveGoal(siteId)
  const remove = useDeleteGoal(siteId)
  const [editor, setEditor] = useState<{ goal?: Goal; trigger?: HTMLButtonElement } | null>()
  const createButton = useRef<HTMLButtonElement>(null)
  const empty = goals.data?.length === 0

  if (empty && canEdit && editor === undefined) setEditor({})
  const goalId = editor?.goal?.id
  const deleted = goalId !== undefined && goals.data !== undefined && !goals.data.some((goal) => goal.id === goalId)

  const currentEditor = useRef(editor)
  useLayoutEffect(() => {
    currentEditor.current = editor
    if (editor?.trigger?.isConnected) document.getElementById('goal-name')?.focus()
  }, [editor])

  function closeEditor() {
    setEditor(null)
    const trigger = editor?.trigger
    if (trigger?.isConnected) trigger.focus()
    else createButton.current?.focus()
  }

  const conversions = useStats({
    siteId,
    dateRange,
    metrics: ['conversions', 'visits'] as StatsQuery['metrics'],
    dimensions: ['goal'],
    filters: [],
    timezone,
  })
  const conversionByGoal = new Map(
    (conversions.data?.rows ?? []).map((row) => [String(row.goal ?? ''), Number(row.conversions)]),
  )
  const visits = conversions.data?.totals?.visits
  const refused = refusal(conversions)

  return (
    <PageContainer>
      <PageHeader title={pagesReportGoals.page.title} description={pagesReportGoals.page.description} actions={toolbar} />
      <div className="grid min-w-0 grid-cols-1 gap-4">
        {canEdit && goals.data ? (
          <Button
            ref={createButton}
            className="h-auto min-h-9 max-w-full justify-self-end whitespace-normal wrap-anywhere max-sm:min-h-11"
            type="button"
            aria-expanded={!!editor && !editor.goal}
            onClick={(event) => {
              if (editor && !editor.goal) closeEditor()
              else setEditor({ trigger: event.currentTarget })
            }}
          >
            <PlusIcon data-icon="inline-start" />
            {pagesReportGoals.editor.createTitle}
          </Button>
        ) : null}
        {canEdit && editor ? <GoalEditor
          projectCurrency={revenueCurrency}
          currencyState={revenueCurrencyState}
          goal={editor.goal}
          suggest={orgId === undefined ? undefined : { siteId, orgId, dateRange }}
          pending={save.isPending}
          creating={!editor.goal || deleted}
          onCancel={closeEditor}
          onSave={async (input) => {
            await save.mutateAsync({ id: deleted ? undefined : goalId, input })
            if (currentEditor.current === editor) closeEditor()
          }}
        /> : null}
        <section aria-label={pagesReportGoals.page.title} className="relative overflow-x-auto rounded-lg bg-card focus-visible:ring-2 focus-visible:ring-ring" tabIndex={0}>
          {refused && goals.data?.length ? <p className="px-4 pt-3 text-sm text-muted-foreground" role="status">{refused}</p> : null}
          <table className="w-full text-sm">
            <thead className="text-start text-muted-foreground"><tr><th className="px-4 py-3 font-medium">{pagesReportGoals.page.columns.goal}</th><th className="px-4 py-3 text-end font-medium">{pagesReportGoals.page.columns.conversions}</th><th className="px-4 py-3 text-end font-medium">{pagesReportGoals.page.columns.rate}</th><th className="px-4 py-3 text-end font-medium">{pagesReportGoals.page.columns.revenue}</th><th className="px-4 py-3 text-end font-medium">{pagesReportGoals.page.columns.averageRevenue}</th>{canEdit ? <th><span className="sr-only">{pagesReportGoals.page.columns.actions}</span></th> : null}</tr></thead>
            <tbody>
              {(goals.data ?? []).map((goal) => <GoalRow
                conversionsQuery={conversions}
                conversions={conversions.data ? (conversionByGoal.get(String(goal.id)) ?? 0) : undefined}
                dateRange={dateRange}
                canEdit={canEdit}
                goal={goal}
                key={goal.id}
                siteId={siteId}
                timezone={timezone}
                visits={visits}
                onEdit={(trigger) => setEditor({ goal, trigger })}
                onDelete={async () => {
                  await remove.mutateAsync(goal.id)
                  setEditor((current) => current?.goal?.id === goal.id ? { trigger: current.trigger } : current)
                }}
              />)}
            </tbody>
          </table>
          {goals.isPending ? <p className="p-5 text-sm text-muted-foreground" role="status">{pagesReportGoals.page.loading}</p> : null}
          {goals.isError ? <div className="p-5" role="alert">{pagesReportGoals.page.loadFailed} <Button variant="outline" size="sm" onClick={() => void goals.refetch()}>{pagesReportGoals.page.retryGoals}</Button></div> : null}
          {!goals.isPending && !goals.isError && empty ? <FeatureEmptyState kind="goals" noAction /> : null}
        </section>
      </div>
    </PageContainer>
  )
}

function GoalRow({ goal, siteId, dateRange, timezone, conversionsQuery, conversions, visits, canEdit, onEdit, onDelete }: {
  canEdit: boolean
  goal: Goal
  siteId: number
  dateRange: GoalsPageProps['dateRange']
  timezone: string
  conversionsQuery: ReturnType<typeof useStats>
  conversions: number | undefined
  visits: number | undefined
  onEdit: (trigger: HTMLButtonElement) => void
  onDelete: () => Promise<void>
}) {
  const rate = conversions === undefined || visits === undefined || !Number.isFinite(conversions) || !Number.isFinite(visits)
    ? undefined : visits > 0 ? (conversions / visits) * 100 : 0
  const description = goal.kind === 'scroll' ? pagesReportGoals.page.scrollDescription(String(goal.scroll_threshold), goal.value) : null
  return (
    <tr >
      <th scope="row" className="max-w-56 px-4 py-3 text-start font-medium" title={goal.name}>
        <span className="block truncate">{goal.name}</span>
        {description ? <span className="block truncate text-xs font-normal text-muted-foreground">{description}</span> : null}
      </th>
      <MetricCell metric="conversions" queries={[conversionsQuery]} value={conversions} format={fmt.number} />
      <MetricCell metric="conversionRate" queries={[conversionsQuery]} value={rate} format={fmt.percent} />
      {goal.currency ? goal.kind === 'event'
        ? <RevenueCells conversions={conversionsQuery} currency={goal.currency} dateRange={dateRange} goal={goal} siteId={siteId} timezone={timezone} />
        : <td colSpan={2} className="px-4 py-3 text-end text-muted-foreground">{pagesReportGoals.page.revenueUnavailable}</td>
        : <><td className="px-4 py-3 text-end text-muted-foreground">—</td><td className="px-4 py-3 text-end text-muted-foreground">—</td></>}
      {canEdit ? <td className="px-4 py-2 text-end whitespace-nowrap">
        <Button size="sm" type="button" variant="ghost" aria-label={pagesReportGoals.page.editNamed(goal.name)} onClick={(event) => onEdit(event.currentTarget)}>{pagesReportGoals.page.edit}</Button>
        <ConfirmDangerDialog
          trigger={<Button size="sm" type="button" variant="ghost" aria-label={pagesReportGoals.page.deleteNamed(goal.name)}>{pagesReportGoals.page.delete}</Button>}
          title={pagesReportGoals.page.deleteTitle(goal.name)}
          description={pagesReportGoals.page.deleteBody}
          confirmLabel={pagesReportGoals.page.deleteConfirm}
          onConfirm={onDelete}
        />
      </td> : null}
    </tr>
  )
}

function RevenueCells({ conversions, goal, siteId, dateRange, currency, timezone }: { conversions: ReturnType<typeof useStats>; goal: Goal; siteId: number; dateRange: GoalsPageProps['dateRange']; currency: string; timezone: string }) {
  const revenue = useStats({
    siteId,
    dateRange,
    metrics: ['total_revenue', 'average_revenue'],
    filters: [
      { dimension: 'goal_id', operator: 'is', values: [String(goal.id)] },
      { dimension: 'revenue_currency', operator: 'is', values: [currency] },
    ],
    timezone,
  })
  const formatter = new Intl.NumberFormat(activeLocale(), { style: 'currency', currency })
  const refused = refusal(revenue)
  if (refused && !revenue.isFetching) {
    return <td colSpan={2} className="px-4 py-3 text-end text-xs text-muted-foreground">{!refusal(conversions) ? refused : revenue.error?.code === 'goal_changed' ? pagesReportGoals.page.goalChanged : '—'}</td>
  }
  if (revenue.isPending || revenue.isFetching || revenue.isError || !Number.isFinite(revenue.data?.totals?.total_revenue) || !Number.isFinite(revenue.data?.totals?.average_revenue)) {
    return <MetricCell metric="revenue" queries={[revenue]} value={undefined} format={formatter.format} colSpan={2} />
  }
  return <>
    <MetricCell metric="revenue" queries={[revenue]} value={revenue.data?.totals?.total_revenue} format={formatter.format} />
    <MetricCell metric="averageRevenue" queries={[revenue]} value={revenue.data?.totals?.average_revenue} format={formatter.format} />
  </>
}

/** Why there is no number for this range. Asking again gives the same answer. */
function refusal(query: ReturnType<typeof useStats>): string | undefined {
  return query.error?.available_from ? query.error.detail : undefined
}

function MetricCell({ metric, queries, value, format, colSpan }: {
  colSpan?: number
  metric: keyof typeof pagesReportGoals.metrics
  queries: ReturnType<typeof useStats>[]
  value: number | undefined
  format: (value: number) => string
}) {
  const text = pagesReportGoals.metrics[metric]
  const pending = queries.some((query) => query.isPending || query.isFetching)
  const failed = queries.some((query) => query.isError)
  const missing = value === undefined || !Number.isFinite(value)
  return <td colSpan={colSpan} className="px-4 py-3 text-end tabular-nums">
    {!pending && queries.some(refusal) ? <span className="text-muted-foreground">—</span> : pending ? <span className="text-muted-foreground" role="status">{text.loading}</span>
      : failed || missing ? <span className="text-muted-foreground">
        <span role={failed ? 'alert' : undefined}>{failed ? text.failed : text.unavailable}</span>
        <Button className="ms-2" size="sm" type="button" variant="outline" aria-label={text.retry} onClick={() => { for (const query of queries) void query.refetch() }}>{pagesReportGoals.page.retry}</Button>
      </span>
      : format(value)}
  </td>
}
