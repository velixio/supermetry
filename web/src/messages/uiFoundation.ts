import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the shared foundation components (skip link, confirm dialog, reauth dialog).
export const uiFoundation = {
  skipToContent: 'Skip to content',
  confirm: {
    cancel: 'Cancel',
    typeToConfirm: 'Type {name} to confirm',
  },
  reauth: {
    title: 'Confirm it is you',
    description: 'Enter your password to continue with this sensitive action.',
    password: 'Password',
    submit: 'Confirm',
    submitting: 'Confirming…',
    cancel: 'Cancel',
    invalid: 'That password or code is not correct. Try again.',
    failed: 'Could not confirm your identity. Try again in a moment.',
  },
  /** link is the text of the sign-in page's "Forgot password?" link, command is for the server's command line. */
  noPassword: fmt('Your account has no password, and this action needs one. Sign out, choose “{link}” on the sign-in page and set a password with the emailed link. Then sign in with it and repeat the action. If no email arrives, ask an administrator of this server. If you are its only administrator, run “{command}” with your email address on the server.', (link: string, command: string) => ({ link, command })),
  /** The same while people sign in only through the provider: a new password would not let this person in again. */
  noPasswordStay: fmt('Your account has no password, and this action needs one. Do not sign out, because you could not sign in again. Ask an administrator of this server for help. If you are its only administrator, run “{command}” with your email address on the server.', (command: string) => ({ command })),
}

registerCatalogue('uiFoundation', uiFoundation)
