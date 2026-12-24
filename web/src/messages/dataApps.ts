import { registerCatalogue } from '@/lib/i18n'

// Text held by the app (crash reporting) data helpers: period names, SDK setup notes, value formatting
// and form validation. Read them when rendering or inside functions, never at module scope.
export const dataApps = {
  periods: {
    today: 'Today',
    '7d': 'Last 7 days',
    '28d': 'Last 28 days',
    '30d': 'Last 30 days',
    '91d': 'Last 91 days',
    '6mo': 'Last 6 months',
    '12mo': 'Last 12 months',
  },
  notAvailable: 'n/a',
  sdk: {
    releaseSentence: 'Sentry SDKs send sessions only when `release` is set in `Sentry.init`. Without it, crash-free rates fall back to error events.',
    labels: {
      browser: 'JavaScript (browser)',
      cocoa: 'Cocoa (iOS, macOS)',
    },
    notes: {
      electron: 'npm install @sentry/electron. Call init in the main process, before app ready.',
      android: 'Add io.sentry:sentry-android to your Gradle dependencies.',
      java: 'Add the newest version of io.sentry:sentry from Maven Central to your Gradle or Maven dependencies.',
      cocoa: 'Add the Sentry package with Swift Package Manager or CocoaPods.',
    },
  },
  featureSets: {
    noNames: 'Enter at least one event name.',
    tooManyNames: 'A feature set holds at most 20 event names.',
  },
}

registerCatalogue('dataApps', dataApps)
