import { registerCatalogue } from '@/lib/i18n'

// Strings of the app shell and of small shared components that every page loads.
// Kept short because it is part of the initial bundle. Read them when rendering, never at module scope.
export const shell = {
  unknown: 'Unknown',
  errorState: { fallback: 'This data could not be loaded.', retry: 'Retry' },
  routePending: { label: 'Loading page' },
  infoTip: { moreInfo: 'More info', about: 'About {title}' },
  breadcrumb: { label: 'breadcrumb', more: 'More' },
  sidebar: { toggle: 'Toggle Sidebar', brandHome: 'Supermetry home', replays: 'Replays' },
  poweredBy: 'Powered by Supermetry',
  geolocation: { maxmind: 'IP geolocation by MaxMind', dbip: 'IP geolocation by DB-IP.com' },
  accessDenied: 'You don’t have permission to {subject}. Ask an organization owner or admin for access.',
  organizationNotFound: {
    title: 'Not found',
    body: 'We could not find that organisation',
    available: 'Available organisations',
    dashboard: 'Dashboard',
  },
  privacyBoundary: {
    label: 'Tracking privacy restriction',
    unavailableTitle: 'Unavailable in anonymous tracking mode',
    policyUnknownTitle: 'Tracking policy is unavailable',
    unavailableBody: 'This view uses detailed visitor records or historical data that anonymous tracking keeps restricted. Existing data is retained; changing tracking mode does not delete it.',
    policyUnknownBody: 'Detailed analytics stay restricted until the server provides the instance tracking policy. No detailed visitor data has been requested.',
    supported: 'The dashboard provides supported anonymous analytics. Installation and tracking settings remain available.',
    back: 'Back to dashboard',
  },
  session: {
    logoutFailedTitle: 'Log out could not be confirmed',
    loggingOut: 'Logging out…',
    logoutFailedBody: 'Your session may still be active. Check your connection and retry.',
    retryLogout: 'Retry log out',
    returnToApp: 'Return to app',
    closing: 'Closing this session.',
    checking: 'Checking who is signed in…',
  },
}

registerCatalogue('shell', shell)
