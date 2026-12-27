import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of small report areas: cohorts, annotations, sign-in, dashboards. Read them when rendering, never at module scope.
export const pagesReportMisc = {
  cohorts: {
    relationWithin: 'within the last…',
    relationBefore: 'before the last…',
    remove: 'Remove',
    filterMenuLabel: 'Cohorts',
    filterMenuLoading: 'Loading…',
    filterMenuEmpty: 'No saved cohorts',
    powerUsersLoading: 'Loading power users',
    dataFrom: fmt('Activity is available from {date}. Earlier activity in this window is not counted.', (date: string) => ({ date })),
  },
  annotations: {
    lengthError: 'Annotation text must be between 1 and 200 characters.',
    editTitle: 'Edit annotation',
    addTitle: 'Add annotation',
    description: 'Add context to the dashboard chart for this project-local day.',
    day: 'Day',
    text: 'Annotation',
    save: 'Save annotation',
    add: 'Add annotation',
    deleteTitle: 'Delete this annotation?',
    deleteBody: fmt('"{text}" disappears from the chart for everyone and cannot be restored.', (text: string) => ({ text })),
    deleteConfirm: 'Delete annotation',
  },
  auth: {
    // "New to Supermetry? <link>Create an account</link>"
    signupPrompt: 'New to Supermetry?',
    signupLink: 'Create an account',
  },
  dashboards: {
    switcherLabel: fmt('{trigger}: {name}', (trigger: string, name: string) => ({ trigger, name })),
    kinds: {
      kpi_strip: 'Key figures',
      time_series: 'Trend',
      breakdown: 'Breakdown',
      map: 'Where',
      weekly_rhythm: 'Weekly rhythm',
      obs_metric: 'Custom metric',
    },
    restricted: 'Unavailable in anonymous mode because its labels could identify visitors.',
    cohortFrom: fmt('Activity for the cohort in the filter is available from {date}. Earlier activity is not counted, so people can be missing or included by mistake.', (date: string) => ({ date })),
    funnelStep: fmt('Step {step}', (step: number) => ({ step })),
  },
}

registerCatalogue('pagesReportMisc', pagesReportMisc)
