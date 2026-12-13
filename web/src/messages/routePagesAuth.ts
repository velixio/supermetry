import { registerCatalogue } from '@/lib/i18n'

// Strings of the signed-out routes. Read them when rendering, never at module scope.
export const routePagesAuth = {
  signup: {
    haveAccount: 'Already have an account?',
    loadingSettings: 'Loading signup settings…',
  },
}

registerCatalogue('routePagesAuth', routePagesAuth)
