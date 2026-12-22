import { fmt, registerCatalogue } from '@/lib/i18n'

// The project's user feedback page. The rows share their texts with the issue page (appsMoreIssues.feedback).
export const appsFeedback = {
  title: 'User feedback',
  description: 'What people wrote about your app, newest first.',
  privacy: 'Text is scrubbed. Names and email addresses are not stored, only whether someone left an address.',
  filter: {
    label: 'Filter by issue',
    all: 'All feedback',
    linked: 'With an issue',
    unlinked: 'Without an issue',
  },
  // Read to screen readers after a change of the filter; {filter} is one of the texts above.
  result: {
    count: fmt('{filter}: {count, plural, one {# report} other {# reports}}', (filter: string, count: number) => ({ filter, count })),
    newest: fmt('{filter}: the newest {count} reports', (filter: string, count: number) => ({ filter, count })),
  },
  item: {
    issue: 'Issue:',
    noIssue: 'No issue',
    release: 'Release:',
    environment: 'Environment:',
  },
  loadFailed: 'Could not load the feedback.',
  filteredEmpty: {
    linked: 'No feedback is linked to an issue. A report is linked when it names an error that Supermetry has stored.',
    unlinked: 'All feedback is linked to an issue.',
    showAll: 'Show all feedback',
  },
  empty: {
    title: 'No feedback yet',
    intro: 'Your app sends feedback with the Sentry JavaScript SDK, for the browser or Node. It uses the DSN you already have.',
    setUp: 'Set up the SDK',
    widgetTitle: 'Show a feedback button',
    widget: 'Add the widget where you start the browser SDK. It puts a button and a form on your pages.',
    ownTitle: 'Use your own form',
    own: 'Send the text yourself, in the browser or Node. With the ID of an error, the report is linked to its issue.',
    codeLabel: 'Example code',
    dialogBefore: 'The older report dialog,',
    dialogAfter: ', does not work with Supermetry. Use the widget instead.',
  },
}

registerCatalogue('appsFeedback', appsFeedback)
