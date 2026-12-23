import { fmt, registerCatalogue } from '@/lib/i18n'

// Small strings shared by the settings screens that uiSettings does not cover:
// label tips, API key details, MCP and the authenticator QR code.
// Read them when rendering, never at module scope.
export const pagesSettings = {
  labelTip: {
    about: fmt('About {label}', (label: string) => ({ label })),
  },
  keys: {
    lastUsedClient: fmt('Client: {client}', (client: string) => ({ client })),
    lastUsedCountry: fmt('Country: {country}', (country: string) => ({ country })),
    curlCommand: 'curl command',
    clientConfiguration: fmt('{client} configuration', (client: string) => ({ client })),
  },
  totp: {
    qrLabel: 'Authenticator setup QR code',
    urlTooLong: 'The address is too long for a QR code. Enter the setup key below in your authenticator app instead.',
  },
}

registerCatalogue('pagesSettings', pagesSettings)
