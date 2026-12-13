import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the GitHub stars trending card. Read them when rendering, never at module scope.
export const dataStarsTrending = {
  title: 'GitHub Trending',
  description: 'Tells you when this repository appears on github.com/trending, checked every 10 minutes.',
  enable: 'Watch GitHub Trending',
  loading: 'Loading trending status',
  off: 'Not watching.',
  waiting: 'Watching. The first check is coming up.',
  watching: fmt('Watching. Last checked {when}.', (when: string) => ({ when })),
  watchingNever: 'Watching.',
  unreadable: "Can't read GitHub Trending right now. Nothing is concluded from it, and the history below stays as it was.",
  deferred: fmt('{count, plural, one {# list} other {# lists}} postponed to keep requests polite; they are checked on the next runs.', (count: number) => ({ count })),
  current: 'On trending now',
  nowEmpty: 'Not on any trending list right now.',
  history: 'History',
  historyEmpty: 'No appearances yet.',
  allLanguages: 'All languages',
  daily: 'today',
  weekly: 'this week',
  rank: fmt('#{n}', (n: number) => ({ n })),
  rankLabel: fmt('{list}, {window}, rank {n}', (list: string, window: string, n: number) => ({ list, window, n })),
  best: fmt('best #{n}', (n: number) => ({ n })),
  from: fmt('since {when}', (when: string) => ({ when })),
  span: fmt('{from} to {to}', (from: string, to: string) => ({ from, to })),
  caveat: 'GitHub offers no official feed for trending. This reads the public page on a best-effort basis and may stop working if the page changes.',
}

registerCatalogue('dataStarsTrending', dataStarsTrending)
