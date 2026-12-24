import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the "Sessions & users" page of an app: active installs, engagement, adoption and
// feature sets. Read them when rendering, never at module scope.
export const appsMoreProduct = {
  common: {
    notAvailable: 'n/a',
  },
  activeUsers: {
    title: 'Sessions & users',
    description: 'Daily, weekly and monthly active installs, engagement and feature adoption.',
    loading: 'Loading users…',
    activeInstalls: 'Active installs',
    dauLatest: 'DAU (latest day)',
    dau: 'DAU',
    wau: 'WAU',
    mau: 'MAU',
    stickiness: 'Stickiness',
    newInstalls: 'New installs',
    aboutActiveInstalls: 'About active installs',
    activeInstallsTip: 'Distinct installs per day, over the last 7 days and over the last 30 days.',
    empty: 'No activity in this period.',
    chart: 'Daily, weekly and monthly active installs',
    availableFrom: fmt('This period starts before the data that is still stored. The data is complete from {date}, but the number of new installs can be too high: an install counts as new on its first stored day.', (date: string) => ({ date })),
  },
  adoption: {
    dimensions: { release: 'Release', platform: 'Platform', country: 'Country', os: 'OS', device: 'Device' },
    title: 'Adoption',
    about: 'About adoption',
    tip: 'Installs active in this period. An install reporting two values counts in each, so shares can add up to more than 100%.',
    by: 'Adoption by',
    loading: 'Loading adoption…',
    empty: 'No installs in this period.',
    byDimension: { release: 'Adoption by release', platform: 'Adoption by platform', country: 'Adoption by country', os: 'Adoption by os', device: 'Adoption by device' },
    installs: 'Installs',
    share: 'Share',
    unknown: 'Unknown',
  },
  engagement: {
    loading: 'Loading engagement…',
    label: 'Engagement',
    sessions: 'Sessions',
    sessionsPerUser: 'Sessions per user',
    meanSessionLength: 'Mean session length',
    medianSessionLength: 'Median session length',
    screensPerSession: 'Screens per session',
  },
  features: {
    adoptionOf: fmt('{name} adoption', (name: string) => ({ name })),
    adoption: fmt('{share} ({users} of {activeUsers})', (share: string, users: number, activeUsers: number) => ({ share, users, activeUsers })),
    delete: fmt('Delete {name}', (name: string) => ({ name })),
    enterName: 'Enter a name.',
    nameTooLong: 'The name is at most 80 characters.',
    title: 'Feature adoption',
    about: 'About feature adoption',
    tip: 'Group 1 to 20 product events into a feature and see the share of active installs that used it.',
    empty: 'No feature sets yet.',
    name: 'Feature name',
    events: 'Event names',
    eventsNote: 'One per line or comma separated, 1 to 20.',
    create: 'Create feature set',
  },
}

registerCatalogue('appsMoreProduct', appsMoreProduct)
