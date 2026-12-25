import { fmt, registerCatalogue } from '@/lib/i18n'

const named = (name: string) => ({ name })
const none = () => ({})

// Strings of single sign-on; `name` is the provider's name from the server's settings. Only pages that are
// loaded on demand may import this file, so that it stays out of the first load.
export const sso = {
  continueWith: fmt('Continue with {name}', named),
  or: 'or',
  onlyProvider: fmt('Sign in with your account at {name}.', named),
  administrators: fmt('Only administrators can sign in with a password here, until one of them has connected an account at {name}.', named),
  asAdministrator: 'Sign in as an administrator',
  passwordOff: fmt('You cannot sign in to this server with a password. Continue with {name}.', named),
  passwordSaved: fmt('Your password is saved. It confirms important actions. To sign in, continue with {name}.', named),
  mayBeConnected: fmt('If your account was connected to {name}, it still is. You can check that under Account → Security.', named),
  stillConnected: fmt('Your account is still connected to {name}. Whoever can use the account there can sign in here.', named),
  checkConnection: 'Check the connection',
  invitedAddress: fmt('At {name}, use the account with the address {email}.', (name: string, email: string) => ({ name, email })),
  // After a failed visit to the provider, if somebody is signed in to Supermetry in this browser.
  signedIn: {
    title: 'You are still signed in',
    body: fmt('Nothing has changed: you are signed in to Supermetry as {email}.', (email: string) => ({ email })),
    open: 'Open Supermetry',
  },
  // Why a visit to the provider failed, by the reason the server gives.
  errors: {
    rate_limited: fmt('Too many attempts. Wait a minute and try again.', none),
    setup: fmt('This server has no administrator yet. Open the setup link first.', none),
    expired: fmt('The visit to {name} took too long or was interrupted. Try again.', named),
    no_account: fmt('Your account at {name} is not connected to a Supermetry account. Ask for an invitation. If you already have a Supermetry account, connect it under Account → Security.', named),
    noAccountNoPassword: fmt('Your account at {name} is not connected to a Supermetry account. Ask an administrator of this server for an invitation, or for help if you already have a Supermetry account.', named),
    exists: fmt('A Supermetry account with your email address exists, but it is not connected to {name}. Sign in with your password and connect it under Account → Security.', named),
    existsNoPassword: fmt('A Supermetry account with your email address exists, but it is not connected to {name}. Ask an administrator of this server for help.', named),
    account: fmt('Your account is disabled, or its password must be reset first. Ask an administrator of this server.', none),
    email: fmt('This invitation is for another email address. Use the invited account at {name}, or ask for a new invitation.', named),
    invitation: fmt('This invitation was used, has expired or was withdrawn. Ask for a new one.', none),
    person: fmt('Someone else signed in at {name}, or your session here has changed. Try again with your own account.', named),
    not_connected: fmt('Your account does not confirm at {name}. Reload the page and confirm with your password.', named),
    not_fresh: fmt('Your confirmation ran out while you were at {name}, or {name} did not ask you to sign in again. Try again and confirm once more.', named),
    needs_password: fmt('{name} does not say when you signed in, so it cannot confirm that it is you. Set a password and confirm with that.', named),
    connected: fmt('Your account is already connected. To connect another one, disconnect it first.', none),
    taken: fmt('This account at {name} is already connected to another Supermetry account. Disconnect it there first.', named),
    unavailable: fmt('{name} cannot be reached at the moment. Try again later.', named),
    denied: fmt('{name} refused the sign-in, or you cancelled it.', named),
    clock: fmt('The clocks of this server and {name} differ. Tell an administrator of this server.', named),
    provider: fmt('Supermetry cannot use the answer from {name}. Tell an administrator of this server.', named),
    server: fmt('Something went wrong on this server. Try again. If it happens again, tell an administrator.', none),
  },
  account: {
    title: 'Single sign-on',
    connected: fmt('Your account is connected to {name}.', named),
    connectedAs: fmt('Connected to {email} at {name}. If this is not your account, disconnect it now.', (email: string, name: string) => ({ email, name })),
    notConnected: fmt('Connect your account to sign in with {name}. You then confirm who you are and sign in there.', named),
    connect: fmt('Connect to {name}', named),
    disconnect: fmt('Disconnect from {name}', named),
    disconnected: fmt('Disconnected from {name}.', named),
    noPassword: fmt('Your account has no password, so {name} is your only way to sign in. To disconnect, set a password first.', named),
    setPassword: 'Set a password',
    onlyWay: fmt('You cannot disconnect, because people sign in to this server only with {name}.', named),
  },
  confirm: {
    description: fmt('Sign in again at {name} to confirm that it is you. It opens in a new tab. Then come back here.', named),
    open: fmt('Confirm at {name}', named),
    next: 'When you are done in the other tab, choose Continue.',
    blocked: 'Your browser blocked the new tab. Use this link instead.',
    continue: 'Continue',
    cancelled: 'You did not confirm, so nothing was changed.',
    notYet: 'You have not confirmed yet. Finish in the other tab, then choose Continue.',
  },
  done: {
    confirmed: 'Confirmed. Close this tab, go back to the other one and choose Continue.',
    failed: 'Close this tab, go back to the other one and try again.',
    afterPassword: 'When your password is set, reload the page in the other tab and try again.',
  },
  admin: {
    connected: fmt('Connected to {name}', named),
    notConnected: fmt('Not connected to {name}', named),
    disconnectBody: fmt('This person can no longer sign in with {name} and is signed out where they did. They can connect again themselves.', named),
    noPassword: 'This person has no password and could not sign in any more. Send a password reset link first. Disconnect when they have set a password.',
    ownOnly: 'Administrators can only disconnect their own account.',
    inviteOnly: fmt('People sign in only with {name}, so you cannot create accounts here. Invite people to an organization instead.', named),
  },
}

registerCatalogue('sso', sso)
