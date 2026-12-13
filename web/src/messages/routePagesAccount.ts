import { registerCatalogue } from '@/lib/i18n'

// Strings of the account routes: section tabs, security page and "add organization". Read them when rendering, never at module scope.
export const routePagesAccount = {
  nav: {
    label: 'Account settings',
    profile: 'Profile',
    security: 'Security',
    sessions: 'Sessions',
    notifications: 'Notifications',
  },
  newOrganization: {
    title: 'Add organization',
    description: 'You will be its owner. Add its first project next.',
    name: 'Organization name',
    creating: 'Creating…',
    failed: 'The organization could not be created.',
  },
  security: {
    title: 'Account security',
    description: 'Protect your account with an authenticator and offline recovery codes.',
    authenticatorApp: 'Authenticator app',
    enabled: 'Two-factor authentication is enabled.',
    notEnabled: 'Require a time-based code when signing in.',
    confirm: 'Confirm',
    regenerateRecoveryCodes: 'Regenerate recovery codes',
    disableAuthenticator: 'Disable authenticator',
    setUpAuthenticator: 'Set up authenticator',
    disable2fa: 'Disable 2FA',
    regenerateCodes: 'Regenerate codes',
    continue: 'Continue',
    enterPassword: 'Enter your current password.',
    enterPasswordAndCode: 'Enter your current password and a current authenticator or recovery code.',
    done: 'Done',
    currentPassword: 'Current password',
    code: 'Authentication or recovery code',
    codeOnce: 'Each authenticator code can be used only once.',
    cancel: 'Cancel',
  },
}

registerCatalogue('routePagesAccount', routePagesAccount)
