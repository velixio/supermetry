import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the Funnels page, the funnel builder and the funnel chart. Read them when rendering, never at module scope.
export const pagesReportFunnels = {
  page: {
    title: 'Funnels',
    description: 'See where sessions or visitors continue and where they leave.',
    descriptionApp: 'See where sessions or installs continue and where they leave.',
    saved: 'Saved funnels',
    missing: 'This funnel no longer exists.',
    loading: 'Loading funnels…',
    countBy: 'Count by',
    showResult: 'Show result',
    sessions: 'Sessions',
    visitors: 'Visitors',
    installs: 'Installs',
    countByHelp: 'Profile-linked visitors can continue across sessions. Anonymous visitors only link within one project-local day.',
    window: 'Conversion window',
    windows: { session: 'Same session', hour: '1 hour', day: '24 hours', week: '7 days' },
    name: 'Funnel name',
    untitled: 'Untitled funnel',
    create: 'New funnel',
    deleteNamed: fmt('Delete {name}', (name: string) => ({ name })),
    deleteTitle: fmt('Delete the funnel "{name}"?', (name: string) => ({ name })),
    deleteBody: 'Only the saved steps are deleted. Visits and events stay: a new funnel with the same steps shows the same numbers again.',
    deleteConfirm: 'Delete funnel',
    stepFallback: fmt('Step {step}', (step: number) => ({ step })),
  },
  builder: {
    errors: {
      twoSteps: 'Add at least two steps.',
      stepValue: 'Every step needs a value.',
    },
    step: fmt('Step {step}', (step: number) => ({ step })),
    moveUp: fmt('Move step {step} up', (step: number) => ({ step })),
    moveDown: fmt('Move step {step} down', (step: number) => ({ step })),
    remove: fmt('Remove step {step}', (step: number) => ({ step })),
    stepType: fmt('Step {step} type', (step: number) => ({ step })),
    stepMatch: fmt('Step {step} match', (step: number) => ({ step })),
    types: { page: 'Page', event: 'Event' },
    matches: { exact: 'Exact', prefix: 'Prefix', wildcard: 'Wildcard' },
    addStep: 'Add step',
    save: 'Save funnel',
    saveChanges: 'Save changes',
  },
  chart: {
    label: 'Funnel results',
    // Keyed by the chart's countLabel prop.
    counts: {
      Sessions: { label: 'Sessions', caption: 'Funnel step sessions and conversion from the previous step' },
      Visitors: { label: 'Visitors', caption: 'Funnel step visitors and conversion from the previous step' },
      Installs: { label: 'Installs', caption: 'Funnel step installs and conversion from the previous step' },
    },
    step: 'Step',
    conversion: 'Conversion',
    dropOffColumn: 'Drop-off',
    dropOff: fmt('{percent} drop-off', (percent: string) => ({ percent })),
  },
}

registerCatalogue('pagesReportFunnels', pagesReportFunnels)
