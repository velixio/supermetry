import { createContext, useContext, useEffect, useId, useState, type ReactNode } from 'react'

const PageContext = createContext<((answer: string, day: string | undefined) => void) | null>(null)

/** The last of the days: from it on, every answer is complete. */
export function lastDay(days: (string | undefined)[]): string | undefined {
  return days.filter((day) => day !== undefined).sort().at(-1)
}

/** Tells the page around, if it collects them, from which day on the cohort in the filter of an answer is complete. */
export function useCohortStart(day: string | undefined): void {
  const report = useContext(PageContext)
  const answer = useId()
  useEffect(() => {
    if (!report || !day) return
    report(answer, day)
    return () => report(answer, undefined)
  }, [answer, day, report])
}

/** True where the page has one line for all answers, so that a card needs none of its own. */
export function usePageTellsCohortStart(): boolean {
  return useContext(PageContext) !== null
}

/** Collects the days of all answers inside, and shows one line for them. */
export function CohortStart({ line, children }: { line: (day: string) => ReactNode; children: ReactNode }) {
  const [days, setDays] = useState<Record<string, string | undefined>>({})
  const [report] = useState(() => (answer: string, day: string | undefined) => setDays((known) => known[answer] === day ? known : { ...known, [answer]: day }))
  const day = lastDay(Object.values(days))
  return (
    <PageContext.Provider value={report}>
      {day ? line(day) : null}
      {children}
    </PageContext.Provider>
  )
}
