import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the Retention page and its heatmap. Read them when rendering, never at module scope.
export const pagesReportRetention = {
  page: {
    title: 'Retention',
    descriptionProfile: 'See how many identified users return in later cohort periods.',
    descriptionApp: 'See how many installs return in later cohort periods.',
    descriptionAnonymous: 'See how many daily identities return for another session on the same day.',
    identifyBy: 'Identify visitors by',
    identities: { anonymous: 'Anonymous day', profile: 'Identity profile' },
    groupBy: 'Group cohorts by',
    intervals: { day: 'Day', week: 'Week', month: 'Month' },
    loading: 'Loading retention',
  },
  heatmap: {
    cell: fmt('{count, plural, one {# visitor} other {# visitors}}, {percent}', (count: number, percent: string) => ({ count, percent })),
    installCell: fmt('{count, plural, one {# install} other {# installs}}, {percent}', (count: number, percent: string) => ({ count, percent })),
    installTitle: 'Returning installs',
    installNote: 'This view follows installs that send data again on later days.',
    profileTitle: 'Profile retention',
    anonymousTitle: 'Within-day returning sessions',
    profileNote: 'This view follows identified users returning across days.',
    anonymousNote: 'Supermetry cannot identify the same person across days. This view counts further sessions on the same day; week and month views group these days without linking them.',
    cohort: 'Cohort',
    size: 'Size',
    period: {
      day: fmt('Day {index}', (index: number) => ({ index })),
      week: fmt('Week {index}', (index: number) => ({ index })),
      month: fmt('Month {index}', (index: number) => ({ index })),
    },
    firstSession: 'Session 1',
    returnN: fmt('Return {index}', (index: number) => ({ index })),
  },
}

registerCatalogue('pagesReportRetention', pagesReportRetention)
