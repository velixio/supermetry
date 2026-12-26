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
