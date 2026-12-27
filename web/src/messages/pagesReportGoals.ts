import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the Goals page and the goal editor. Read them when rendering, never at module scope.
export const pagesReportGoals = {
  page: {
    goalChanged: 'Added or changed later',
    title: 'Goals',
    description: 'Track the pages and events that matter.',
    columns: {
      goal: 'Goal',
      conversions: 'Conversions',
      rate: 'Rate',
      revenue: 'Revenue',
      averageRevenue: 'Average revenue',
      actions: 'Actions',
    },
    loading: 'Loading goals…',
    loadFailed: 'Goals could not be loaded.',
    retryGoals: 'Retry goals',
    scrollDescription: fmt('Scroll ≥ {threshold}% on {page}', (threshold: string, page: string) => ({ threshold, page })),
    revenueUnavailable: 'Revenue unavailable for this goal',
    edit: 'Edit',
    editNamed: fmt('Edit {name}', (name: string) => ({ name })),
    delete: 'Delete',
    deleteNamed: fmt('Delete {name}', (name: string) => ({ name })),
    deleteTitle: fmt('Delete the goal "{name}"?', (name: string) => ({ name })),
    deleteBody: 'Its conversions disappear from all reports, and alerts for this goal are deleted. Visits and events stay: a new goal with the same rule shows the same numbers again.',
    deleteConfirm: 'Delete goal',
    retry: 'Retry',
  },
  // One set of cell messages per metric, so each sentence stays whole.
  metrics: {
    conversions: {
      loading: 'Loading conversions…',
      failed: 'Could not load conversions',
      unavailable: 'Conversions unavailable',
      retry: 'Retry conversions',
    },
    conversionRate: {
      loading: 'Loading conversion rate…',
      failed: 'Could not load conversion rate',
      unavailable: 'Conversion rate unavailable',
      retry: 'Retry conversion rate',
    },
    revenue: {
      loading: 'Loading revenue…',
      failed: 'Could not load revenue',
      unavailable: 'Revenue unavailable',
      retry: 'Retry revenue',
    },
    averageRevenue: {
      loading: 'Loading average revenue…',
      failed: 'Could not load average revenue',
      unavailable: 'Average revenue unavailable',
      retry: 'Retry average revenue',
    },
  },
  editor: {
    editTitle: 'Edit goal',
    createTitle: 'Create a goal',
    name: 'Goal name',
    type: 'Goal type',
    kinds: { page: 'Page', event: 'Event', scroll: 'Scroll depth' },
    match: 'Match',
    matches: { exact: 'Exact', prefix: 'Prefix', wildcard: 'Wildcard' },
    value: 'Goal value',
    scrollThreshold: 'Scroll threshold (%)',
    scrollThresholdHelp: 'Counts a visit when someone scrolls at least this far on a matching page',
    trackRevenue: 'Track revenue',
    trackRevenueIn: fmt('Track revenue in {currency}', (currency: string) => ({ currency })),
    currencyConflict: 'Revenue goals are paused because historical currencies conflict.',
    currencyUnconfigured: 'Set the project currency before enabling revenue.',
    legacyCurrency: fmt('This legacy goal uses {currency}. Disable revenue explicitly before editing it.', (currency: string) => ({ currency })),
    projectCurrency: fmt('Revenue uses the project\'s permanent {currency} currency.', (currency: string) => ({ currency })),
    errors: {
      nameAndValue: 'Enter a name and value.',
      scrollThreshold: 'Enter a scroll threshold from 1 to 100.',
    },
    save: 'Save changes',
    create: 'Create goal',
    cancel: 'Cancel',
  },
}

registerCatalogue('pagesReportGoals', pagesReportGoals)
