import { registerCatalogue } from '@/lib/i18n'

// Strings of the project dashboard route. Read them when rendering, never at module scope.
export const routePagesDashboard = {
  policyUnknown: {
    title: 'Tracking policy is unavailable',
    body: 'Reload the policy before opening analytics. No dashboard data has been requested.',
    reload: 'Reload tracking policy',
  },
  anonymousFilters: {
    title: 'These filters are unavailable in anonymous mode',
    body: 'The saved URL includes filters that could reveal identifying data. Clear them to view safe aggregate analytics.',
    clear: 'Clear unavailable filters',
    hint: 'Anonymous analytics: filter by a country, channel, browser, OS, or device row. Saved segments and free-text filters are unavailable.',
    remove: 'Remove {dimension} filter',
  },
  breakdowns: 'Dashboard breakdowns',
}

registerCatalogue('routePagesDashboard', routePagesDashboard)
