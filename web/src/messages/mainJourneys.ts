import { fmt, registerCatalogue } from '@/lib/i18n'

// Journeys page.
export const mainJourneys = {
  title: 'User journeys',
  description: 'Pages visitors viewed in order. Repeats are collapsed.',
  direction: 'Journey direction',
  startingAt: 'Starting at',
  endingAt: 'Ending at',
  startPage: 'Start page',
  endPage: 'End page',
  anyPage: 'Any page',
  steps: 'Steps',
  apply: 'Apply',
  results: 'Journey results',
  diagram: 'User journey path flow',
  links: 'Journey links',
  path: 'Path',
  visitorsHeading: 'Visitors',
  loading: 'Loading journeys',
  scrollHint: 'Scroll sideways to see all steps.',
  exit: 'Exit',
  other: 'Other',
  // n picks the form, count is the number as shown.
  visitors: fmt('{n, plural, one {{count} visitor} other {{count} visitors}}', (n: number, count: string) => ({ n, count })),
} as const

registerCatalogue('mainJourneys', mainJourneys)
