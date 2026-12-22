import { registerCatalogue } from '@/lib/i18n'

// Strings of components/SecondFactorField.tsx.
export const secondFactor = {
  label: 'Authentication code',
  hint: 'Six-digit code from your authenticator app. Each code works once.',
  invalid: 'Enter the six-digit code from your authenticator app.',
  useRecovery: 'Use a recovery code',
  recoveryLabel: 'Recovery code',
  recoveryHint: 'One of the recovery codes you saved. Each code works once.',
  recoveryInvalid: 'Enter one of your recovery codes.',
  useApp: 'Use a code from your app',
}

registerCatalogue('secondFactor', secondFactor)
