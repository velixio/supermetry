import type { ReactNode } from 'react'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { dataErrors } from '@/messages/dataErrors'

import type { GoalFilterProblem } from './goalNames'

/** In place of the reports of a page that cannot use the filter by a goal. The filter itself is in the bar above, except in the side panel. */
export function GoalFilterNotice({ problem, filtered = true }: { problem: GoalFilterProblem; filtered?: boolean }) {
  const t = dataErrors.goalFilter
  return (
    <section className="rounded-lg bg-card p-5 text-sm" role="status">
      {problem === 'gone' ? <><p className="font-medium">{t.gone}</p>{filtered ? <p className="mt-1 text-muted-foreground">{t.goneHint}</p> : null}</> : <p>{t[problem]}</p>}
    </section>
  )
}

/** The whole page, for reports that place the title and the filters themselves. */
export function GoalFilterPage({ title, toolbar, problem }: { title: string; toolbar: ReactNode; problem: GoalFilterProblem }) {
  return (
    <PageContainer>
      <PageHeader title={title} actions={toolbar} />
      <GoalFilterNotice problem={problem} />
    </PageContainer>
  )
}
