import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the signed-out routes. Read them when rendering, never at module scope.
export const routePagesAuth = {
  signup: {
    haveAccount: 'Already have an account?',
    loadingSettings: 'Loading signup settings…',
  },
  // Shown while a self-hosted server has no account. Commands stay in features/auth/SetupHelp.tsx: they are not translated.
  setupHelp: {
    title: 'This server has no account yet',
    intro: 'Create the first account with the one-time setup link. The server wrote it to its log at startup. Run the command for your install on the server, then open the link it prints.',
    composeOn: fmt('Docker Compose on {platform}', (platform: string) => ({ platform })),
    composeFolder: 'Run it in the folder with your Compose file.',
    restart: 'The link does not expire, but every restart replaces it with a new one. If you cannot find it, restart Supermetry and run the command again.',
    signupNote: 'This server has no account yet. Create the administrator with the one-time setup link first.',
    findLink: 'How to find the setup link',
  },
}

registerCatalogue('routePagesAuth', routePagesAuth)
