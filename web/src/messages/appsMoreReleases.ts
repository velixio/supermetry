import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the releases list, a release page, the release comparison and the release health cards
// of an app. Read them when rendering, never at module scope.
export const appsMoreReleases = {
  common: {
    allReleases: 'All releases',
    adoption: 'Adoption',
    crashFreeSessions: 'Crash-free sessions',
    crashFreeUsers: 'Crash-free users',
    sessions: 'Sessions',
    newIssues: 'New issues',
    // Shown under a rate that was computed from error events instead of tracked sessions.
    eventsNote: 'from error events',
  },
  compare: {
    ratesFromEvents: 'Rates from error events.',
    ratesFromSessions: 'Rates from tracked sessions.',
    release: fmt('Release {release}', (release: string) => ({ release })),
    commits: 'Commits',
    // A release that is not picked yet is passed as "?".
    title: fmt('Compare {a} and {b}', (a: string, b: string) => ({ a, b })),
    description: 'Delta is the second release minus the first.',
    pickTwo: 'Pick two releases on the releases page to compare them.',
    loading: 'Loading comparison…',
    change: 'Change',
    comparedWith: fmt('{b} compared with {a}.', (b: string, a: string) => ({ b, a })),
    delta: 'Delta',
    onlyIn: fmt('Only in {release}', (release: string) => ({ release })),
    onlyInDescription: fmt('Issues with events in {b} and none in {a}.', (b: string, a: string) => ({ b, a })),
    onlyInEmpty: 'No issues are unique to this release.',
  },
  detail: {
    status: { open: 'Open', archived: 'Archived' },
    noSessions: 'No sessions for this release in this period.',
    rolloutChart: 'Adoption and crash-free sessions per day',
    loading: 'Loading release…',
    created: fmt('Created {day}', (day: string) => ({ day })),
    eventsOnly: 'Seen in events only',
    // Label before the git ref of the release.
    ref: 'ref',
    noCommits: 'No commits',
    // formatted is the count as it is displayed.
    commits: fmt('{formatted} {count, plural, one {commit} other {commits}}', (count: number, formatted: string) => ({ count, formatted })),
    figures: 'Release figures',
    rollout: 'Rollout',
    rolloutDescription: "Share of the app's sessions on this release and its crash-free rate. Dashed lines are deploys.",
    rolloutDescriptionFromEvents: "Share of the app's sessions on this release and its crash-free rate (from error events). Dashed lines are deploys.",
    newIssuesDescription: 'First seen in this release, by event count.',
    newIssuesEmpty: 'No new issues.',
    regressedIssues: 'Regressed issues',
    regressedDescription: 'Issues that came back in this release.',
    regressedEmpty: 'No regressions.',
  },
  health: {
    status: { healthy: 'Healthy', errored: 'Errored', abnormal: 'Abnormal', crashed: 'Crashed' },
    label: 'Release health',
    dailyRate: 'Daily rate.',
    dailyRateFromEvents: 'Daily rate (from error events).',
    noSessions: 'No sessions in this period.',
    chart: 'Daily crash-free sessions',
    sessionStatus: 'Session status',
    sessionCount: fmt('{sessions} sessions.', (sessions: string) => ({ sessions })),
    statusBreakdown: 'Session status breakdown',
    handledVsUnhandled: 'Handled vs unhandled',
    errorCount: fmt('{errors} errors.', (errors: string) => ({ errors })),
    errorsChart: fmt('Handled errors {handled}, unhandled errors {unhandled}', (handled: number, unhandled: number) => ({ handled, unhandled })),
    errors: 'Errors',
    handled: 'Handled',
    unhandled: 'Unhandled',
  },
  table: {
    title: 'Releases',
    description: 'Newest first, with crash-free rates and issue counts.',
    compareSelected: 'Compare selected',
    compareHint: 'Tick two releases to compare them',
    loading: 'Loading releases…',
    empty: 'No releases reported in this period.',
    compare: 'Compare',
    release: 'Release',
    firstSeen: 'First seen',
    lastSeen: 'Last seen',
    installs: 'Installs',
    regressed: 'Regressed',
    compareRelease: fmt('Compare {release}', (release: string) => ({ release })),
  },
}

registerCatalogue('appsMoreReleases', appsMoreReleases)
