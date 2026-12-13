import { registerCatalogue } from '@/lib/i18n'

// Strings of the smaller project routes: revenue, sessions, logs and replays. Read them when rendering, never at module scope.
export const routePagesSite = {
  revenue: {
    unavailableTitle: 'Revenue report unavailable',
    currencyConflict: 'This project has mixed historical currencies. Revenue totals stay unavailable until the conflict is resolved without converting or merging amounts.',
    currencyMissing: 'Choose the project’s permanent revenue currency before viewing totals and breakdowns.',
    openSettings: 'Open project settings',
  },
  sessions: { hasReplay: 'Has replay' },
  logs: { otlpUrl: 'OTLP URL:' },
  // Completes the sentence "You don’t have permission to {subject}."
  replays: { accessSubject: 'watch replays' },
}

registerCatalogue('routePagesSite', routePagesSite)
