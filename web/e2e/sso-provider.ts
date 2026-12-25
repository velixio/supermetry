import { createHash, createSign, generateKeyPairSync, randomBytes } from 'node:crypto'
import { createServer, type Server } from 'node:http'

/** What the server of the tests is configured with (playwright.config.ts). */
export const ssoClient = { id: 'supermetry-e2e', secret: 'e2e-provider-secret', name: 'Example ID' }

const encode = (value: unknown) => Buffer.from(JSON.stringify(value)).toString('base64url')

/**
 * A small OpenID Connect provider for the browser tests, as oidctest is for the Go tests. Its sign-in page has
 * one button to sign in as `person` and one to cancel. It checks the client, the redirect address and PKCE.
 */
export class SSOProvider {
  /** Who signs in next. */
  person = { sub: 'nobody', email: 'nobody@id.test', name: 'Nobody' }
  /** When the person signed in, in seconds before now; null: the provider does not say. */
  signedInAgo: number | null = 0
  /** Pages of the provider that a browser opened. */
  visits = 0
  readonly issuer: string

  private readonly key = generateKeyPairSync('rsa', { modulusLength: 2048 })
  private readonly codes = new Map<string, { challenge: string; nonce: string; redirect: string; claims: Record<string, unknown> }>()
  private readonly server: Server

  constructor(private readonly port: number, private readonly redirectURL: string) {
    this.issuer = `http://127.0.0.1:${port}`
    this.server = createServer((request, response) => {
      const url = new URL(request.url ?? '/', this.issuer)
      const json = (status: number, body: unknown) => response.writeHead(status, { 'Content-Type': 'application/json' }).end(JSON.stringify(body))
      if (url.pathname === '/.well-known/openid-configuration') {
        json(200, {
          issuer: this.issuer, authorization_endpoint: `${this.issuer}/authorize`, token_endpoint: `${this.issuer}/token`, jwks_uri: `${this.issuer}/keys`,
          id_token_signing_alg_values_supported: ['RS256'], token_endpoint_auth_methods_supported: ['client_secret_basic'],
        })
      } else if (url.pathname === '/keys') {
        json(200, { keys: [{ ...this.key.publicKey.export({ format: 'jwk' }), kid: 'e2e', use: 'sig', alg: 'RS256' }] })
      } else if (url.pathname === '/authorize') {
        this.visits++
        const query = url.searchParams
        if (query.get('client_id') !== ssoClient.id || query.get('redirect_uri') !== this.redirectURL || query.get('code_challenge_method') !== 'S256') {
          response.writeHead(400).end('unexpected request')
          return
        }
        const back = (answer: Record<string, string>) => `${this.redirectURL}?${new URLSearchParams({ state: query.get('state') ?? '', ...answer })}`.replaceAll('&', '&amp;')
        const code = randomBytes(16).toString('hex')
        const now = Math.floor(Date.now() / 1000)
        this.codes.set(code, {
          challenge: query.get('code_challenge') ?? '', nonce: query.get('nonce') ?? '', redirect: this.redirectURL,
          claims: { ...this.person, email_verified: true, ...(this.signedInAgo === null ? {} : { auth_time: now - this.signedInAgo }) },
        })
        response.writeHead(200, { 'Content-Type': 'text/html' }).end(`<!doctype html><html lang="en"><title>Example ID</title><h1>Example ID</h1>
          <p><a href="${back({ code })}">Sign in at the provider</a></p><p><a href="${back({ error: 'access_denied' })}">Cancel at the provider</a></p></html>`)
      } else if (url.pathname === '/token') {
        let body = ''
        request.on('data', (chunk) => { body += chunk })
        request.on('end', () => {
          const form = new URLSearchParams(body)
          const [id, secret] = Buffer.from((request.headers.authorization ?? '').replace(/^Basic /, ''), 'base64').toString().split(':').map(decodeURIComponent)
          const granted = this.codes.get(form.get('code') ?? '')
          this.codes.delete(form.get('code') ?? '')
          const challenge = createHash('sha256').update(form.get('code_verifier') ?? '').digest('base64url')
          if (id !== ssoClient.id || secret !== ssoClient.secret) return json(401, { error: 'invalid_client' })
          if (!granted || granted.challenge !== challenge || form.get('redirect_uri') !== granted.redirect) return json(400, { error: 'invalid_grant' })
          const now = Math.floor(Date.now() / 1000)
          const token = `${encode({ alg: 'RS256', kid: 'e2e', typ: 'JWT' })}.${encode({ iss: this.issuer, aud: ssoClient.id, iat: now, exp: now + 300, nonce: granted.nonce, ...granted.claims })}`
          const signature = createSign('RSA-SHA256').update(token).sign(this.key.privateKey).toString('base64url')
          json(200, { access_token: randomBytes(16).toString('hex'), token_type: 'Bearer', expires_in: 300, id_token: `${token}.${signature}` })
        })
      } else {
        response.writeHead(404).end()
      }
    })
  }

  start(): Promise<void> {
    return new Promise((resolve, reject) => this.server.once('error', reject).listen(this.port, '127.0.0.1', resolve))
  }

  stop(): Promise<void> {
    this.server.closeAllConnections()
    return new Promise((resolve) => this.server.close(() => resolve()))
  }
}
