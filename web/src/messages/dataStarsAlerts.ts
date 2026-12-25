import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the GitHub stars star alerts card. Read them when rendering, never at module scope.
export const dataStarsAlerts = {
  title: 'Alerts',
  description: 'Send a message to your notification channels when something notable happens to this repository. Messages carry the repository name, counts and a link, never the names of people.',
  loading: 'Loading alert settings',
  events: 'Alert me when',
  // The names and descriptions that the server sends for each event (internal/ghstars/alerts.go), which are only in English.
  kinds: {
    star_milestone: { label: 'Star milestones', description: 'The repository reaches a round star count such as 100, 500 or 1,000.' },
    star_spike: { label: 'Star spikes', description: 'Stars arrive much faster than usual.' },
    unstar_surge: { label: 'Unstar surges', description: 'An unusual number of stars is removed in a short time.' },
    trending_entered: { label: 'Entered trending', description: 'The repository appears on GitHub trending.' },
    trending_left: { label: 'Left trending', description: 'The repository drops off GitHub trending.' },
  },
  channels: 'Send to',
  noChannels: 'This organization has no notification channels yet.',
  manageChannels: 'Add or edit notification channels',
  disabled: 'disabled',
  needChannel: 'Pick at least one channel, or the alerts have nowhere to go.',
  save: 'Save alerts',
  sendTest: 'Send test alert',
  saved: 'Saved.',
  viewOnly: 'Only owners and admins can change alerts.',
  testResults: 'Test alert results',
  testNone: 'No enabled channel received the test alert.',
  testOk: fmt('Test alert sent to {name}.', (name: string) => ({ name })),
  testFailed: fmt('Could not send to {name}{error, select, none {} other {: {error}}}.', (name: string, error: string) => ({ name, error })),
}

registerCatalogue('dataStarsAlerts', dataStarsAlerts)
