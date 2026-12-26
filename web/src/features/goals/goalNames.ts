import { useCallback } from 'react'

import type { Filter } from '@/lib/search'

import { useGoals } from './api'

/**
 * The name of a goal for the number that reports and filters use. The goals are requested only while a page needs
 * them; until they are there, and for a goal that no longer exists, the number is shown.
 */
export function useGoalName(siteId: number, enabled: boolean): (id: string) => string {
  const { data } = useGoals(siteId, enabled)
  return useCallback((id) => (Array.isArray(data) ? data : []).find((goal) => String(goal.id) === id)?.name ?? `#${id}`, [data])
}

export function isGoalFilter(filter: Filter): boolean {
  return filter.dimension === 'goal_id'
}

/** The filter as it is written for people: the name of the goal in place of its number. */
export function namedGoalFilter(filter: Filter, goalName: (id: string) => string): Filter {
  return isGoalFilter(filter) ? { ...filter, dimension: 'goal', values: filter.values.map(goalName) } : filter
}

/** What a page can do with a filter by a goal; revenue belongs to events, so its page takes only the goals of events. */
export type GoalSupport = 'all' | 'event' | 'none'
export type GoalFilterProblem = 'gone' | 'unsupported' | 'needsEvent'

/**
 * Why the page cannot use its filter by a goal, so that it says so once in place of an error in every report. The goals
 * are requested only when the answer depends on them, and nothing is said until they are there.
 */
export function useGoalFilterProblem(siteId: number, filters: readonly Filter[], support: GoalSupport): GoalFilterProblem | undefined {
  const ids = filters.filter(isGoalFilter).flatMap((filter) => filter.values)
  const { data } = useGoals(siteId, support !== 'none' && ids.length > 0)
  if (ids.length === 0) return undefined
  if (support === 'none') return 'unsupported'
  if (!Array.isArray(data)) return undefined
  const goals = ids.map((id) => data.find((goal) => String(goal.id) === id))
  if (goals.includes(undefined)) return 'gone'
  return support === 'event' && goals.some((goal) => goal?.kind !== 'event') ? 'needsEvent' : undefined
}
