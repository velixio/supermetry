import { registerCatalogue } from '@/lib/i18n'

// Strings of the setup checklist (test report) and the source map upload token section of an app.
// Read them when rendering, never at module scope.
export const appsMoreSetup = {
  testReport: {
    steps: 'Setup steps',
    // Each step is a bold title followed by a plain sentence.
    addKey: { title: '1. Add the key to your build.', body: "Keep it in your app's build configuration." },
    send: { title: '2. Send a test report.', body: 'Replace the placeholder with your key and run it:' },
    copyCommand: 'Copy command',
    check: { title: '3. Check it arrived.' },
    received: 'First report received',
    timedOut: 'No report yet. Check the key and the command.',
    waiting: 'Waiting for first report…',
    checkAgain: 'Check again',
  },
  uploadToken: {
    title: 'Upload source maps',
    // One paragraph with the command name sentry-cli shown as code between the two parts.
    intro: {
      beforeCli: 'Readable JavaScript stack traces need your source maps. An upload token can only upload source maps and manage releases for this app. It works with ',
      afterCli: " and the Sentry bundler plugins; the token carries this server's address, so nothing else needs configuring.",
    },
    copyNow: 'Copy the token now. It is shown only once.',
    token: 'Upload token',
    copy: 'Copy upload token',
    command: 'Upload command',
    create: 'Create upload token',
  },
}

registerCatalogue('appsMoreSetup', appsMoreSetup)
