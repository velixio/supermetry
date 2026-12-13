import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the installation guide: verification, project details, AI prompt, install recipes and ad blockers.
// Read them when rendering, never at module scope.
export const pagesSettingsInstall = {
  verify: {
    button: 'Verify installation',
    checking: 'Waiting for the first event… open your website in another tab.',
    ok: 'Events are arriving. Installation verified.',
    timeout: 'No event yet. Check the common causes below, then try again.',
    error: 'Could not check the status. Try again.',
  },
  copyManual: 'Select the text and press Ctrl+C to copy',
  details: {
    title: 'Your project details',
    // One sentence around two code words: "… pass them as <site> and <host>."
    intro: {
      beforeSite: 'The npm packages and server SDKs need these two values: pass them as',
      betweenSiteAndHost: 'and',
      afterHost: '.',
    },
    projectId: 'Project ID',
    host: 'Host',
    copyProjectId: 'Copy project ID',
    copyHost: 'Copy host',
  },
  aiPrompt: {
    title: 'Install with an AI assistant',
    description: "Copy this prompt into your AI coding assistant. It already contains this project's ID and host.",
    label: 'AI install prompt',
    copy: 'Copy AI prompt',
  },
  recipe: {
    where: 'Where:',
    installStep: '1. Install the package',
    installCommandLabel: fmt('{recipe} install command', (recipe: string) => ({ recipe })),
    copyInstallCommand: fmt('Copy {recipe} install command', (recipe: string) => ({ recipe })),
    addStep: fmt('2. Add it to {where}', (where: string) => ({ where })),
    snippetLabel: fmt('{recipe} snippet', (recipe: string) => ({ recipe })),
    copySnippet: fmt('Copy {recipe} snippet', (recipe: string) => ({ recipe })),
  },
  recipes: {
    title: 'Install recipes',
    description: "Pick your stack. Every snippet already contains this project's ID and host.",
    methodLabel: 'Installation method',
    groups: { browser: 'In the browser', server: 'From your server', mobile: 'In a mobile app' },
  },
  adBlockers: {
    title: 'Ad blockers',
    intro: "The tracker already sends events to neutral URLs for this project, which most blocker rules don't match. Some blockers block the Supermetry domain itself. To count those visitors too, serve tracking from your own domain.",
    proxyTitle: 'Option 1: Proxy through your own domain (recommended)',
    // One sentence around a path: "Your server forwards the tracking requests under </sm/> to <host>. Blockers then …".
    proxyBody: {
      beforePath: 'Your server forwards the tracking requests under',
      afterPath: fmt('to {host}. Blockers then only see your own domain.', (host: string) => ({ host })),
    },
    stepCreateKey: fmt('{step}. Create the project\'s proxy key', (step: number) => ({ step })),
    createKeyBody: "With the key, Supermetry Cloud counts each visitor's own location instead of your server's. Keep it on the server only.",
    createKeyLink: 'Create the proxy key',
    stepAddProxy: fmt('{step}. Add the proxy to your server', (step: number) => ({ step })),
    proxyServerLabel: 'Proxy server',
    stepReplaceSnippet: fmt('{step}. Replace the snippet on your pages', (step: number) => ({ step })),
    // One sentence around a code word: "… render the component with <host=""> instead."
    replaceSnippetBody: {
      beforeCode: 'Load the script from your own domain. With the Next.js proxy, render the component with',
      afterCode: 'instead.',
    },
    firstPartyLabel: 'First-party snippet',
    copyFirstParty: 'Copy first-party snippet',
    serverTitle: 'Option 2: Send events from your server',
    // One sentence around the emphasised name of the recipe group (recipes.groups.server).
    serverBody: {
      beforeGroup: "Events your backend sends can't be blocked, but they miss what only the browser knows: screen size, engagement time, scroll depth and session replay. Use them alongside the script. See",
      afterGroup: 'in the install recipes above.',
    },
  },
}

registerCatalogue('pagesSettingsInstall', pagesSettingsInstall)
