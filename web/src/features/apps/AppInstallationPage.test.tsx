import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('@tanstack/react-router', () => ({
  Link: ({ children, to, params }: { children: React.ReactNode; to: string; params: Record<string, string> }) => <a href={to.replace('$org', params.org).replace('$site', params.site)}>{children}</a>,
}))
const dsnKey = { public_key: 'a'.repeat(32), prefix: 'aaaaaaaa', dsn: 'https://' + 'a'.repeat(32) + '@app.example.com/19', label: 'Production', allowed_origins: ['https://app.example.com'], created_at: '2026-11-15T00:00:00Z', expires_at: null }
const request = vi.hoisted(() => vi.fn())
vi.mock('@/features/settings/privateApi', () => ({ privateRequest: request }))
beforeEach(() => {
  request.mockReset()
  request.mockImplementation(async (method: string, path: string) => {
    if (path.endsWith('/app/dsn-keys')) return method === 'GET' ? { keys: [dsnKey] } : dsnKey
    if (method === 'DELETE') return undefined
    if (method === 'PATCH') return dsnKey
    return {
      keys: [
        { prefix: 'abcd1234', created_at: '2026-11-15T00:00:00Z', expires_at: null },
        { prefix: 'old00000', created_at: '2026-11-01T00:00:00Z', expires_at: '2026-11-22T00:00:00Z' },
      ],
    }
  })
})
const mounts = vi.hoisted(() => ({ count: 0 }))
vi.mock('./TestReportCheck', async () => {
  const { useEffect } = await import('react')
  return {
    TestReportCheck: ({ appId, dsn }: { appId: string; dsn?: string }) => {
      useEffect(() => { mounts.count += 1 }, [])
      return <p>check for {appId} with {dsn}</p>
    },
  }
})

import { AppInstallationPage, appInstallSnippets } from './AppInstallationPage'
import { otelEnvSnippet, otlpEndpoint, sdkSnippets, sentryLogsSnippet, tracingSnippets } from './sdkSnippets'

afterEach(cleanup)

describe('appInstallSnippets', () => {
  it('includes the current public key in every kit when available', () => {
    const key = 'smk_' + 'a'.repeat(39)
    for (const code of Object.values(appInstallSnippets('app', 'https://app.example.com', key))) {
      expect(code).toContain(key)
    }
  })

  const snippets = appInstallSnippets('6quqxuelthfz', 'https://app.supermetry.com')

  it('fills the app ID and host into every kit, with a placeholder for older keys', () => {
    for (const code of [snippets.typescript, snippets.python, snippets.http]) {
      expect(code).toContain('6quqxuelthfz')
      expect(code).toContain('https://app.supermetry.com')
      expect(code).toContain('<your key>')
      expect(code).not.toMatch(/smk_[a-z2-7]{39}/)
    }
  })

  it('keeps Node-only process APIs out of the browser path', () => {
    expect(snippets.typescript).toContain('// Node and the Electron main process:')
    expect(snippets.typescript).toContain('// window.addEventListener("error"')
  })

  it('uses each kit’s own option names', () => {
    expect(snippets.typescript).toContain('appId: "6quqxuelthfz"')
    expect(snippets.typescript).toContain('import { init, startSession')
    expect(snippets.python).toContain('app_id="6quqxuelthfz"')
    expect(snippets.python).toContain('sm.start_session()')
  })

  it('posts the documented wire format over HTTP', () => {
    expect(snippets.http).toContain('POST https://app.supermetry.com/api/public/v1/app-events')
    expect(snippets.http).toContain('X-Supermetry-Key: <your key>')
    expect(snippets.http).toContain('"site": "6quqxuelthfz"')
  })
})

describe('AppInstallationPage', () => {
  it('shows the app ID, host, current key prefix and the rotate link', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <AppInstallationPage org="acme" site="desktop" orgId={1} siteId={19} publicId="6quqxuelthfz" timezone="UTC" />
      </QueryClientProvider>,
    )
    // The Sentry setup comes first: DSN with copy, snippets that set only dsn and release.
    expect(await screen.findByLabelText('DSN')).toHaveValue(dsnKey.dsn)
    expect(screen.getByRole('button', { name: 'Copy DSN' })).toBeInTheDocument()
    expect(screen.getByRole('region', { name: 'Keys and endpoints' })).toContainElement(screen.getByLabelText('OTLP key'))
    expect(screen.getByText(/Without it, crash-free rates fall back to error events\./)).toBeInTheDocument()
    expect(screen.getByText(/Sentry SDKs count an app open per session when/)).toHaveTextContent('Use track() and screen() from the Supermetry kits for custom events and screens.')
    expect(screen.getByLabelText('JavaScript (browser) setup')).toHaveTextContent(`dsn: "${dsnKey.dsn}"`)
    expect(screen.getByLabelText('JavaScript (browser) setup')).toHaveTextContent('release:')
    expect(screen.getByLabelText('App ID')).toHaveValue('6quqxuelthfz')
    expect(screen.getByLabelText('Host')).toHaveValue(window.location.origin)
    expect(await screen.findByText('smk_abcd1234…')).toBeInTheDocument()
    expect(screen.getByText(/The full key will appear automatically after your app sends its next report/)).toBeInTheDocument()
    // After a rotation the old key is listed with its end date.
    expect(screen.getByText('smk_old00000…')).toBeInTheDocument()
    expect(screen.getByText(/^valid until Nov 22, 2026, \d+:\d\d\s[AP]M$/)).toBeInTheDocument()
    expect(screen.getAllByText(/^valid until/)).toHaveLength(1)
    expect(screen.getByRole('link', { name: 'Rotate the key in App settings' })).toHaveAttribute('href', '/app/acme/desktop/settings/app')
    expect(screen.queryByText(/check for 6quqxuelthfz/)).toBeNull()
    fireEvent.click(screen.getByText('Check it works'))
    expect(await screen.findByText(`check for 6quqxuelthfz with ${dsnKey.dsn}`)).toBeInTheDocument()
    // The old kits live in a collapsed section.
    const legacy = screen.getByText('Legacy kits', { selector: 'summary' }).closest('details')!
    expect(legacy).not.toHaveAttribute('open')
    expect(legacy).not.toContainElement(screen.getByLabelText('App ID'))
    // The kits are not published yet: the TypeScript tab builds and packs the kit before installing it.
    expect(screen.getByLabelText('TypeScript install')).toHaveTextContent('npm run build && npm pack')
  })

  it('leaves the check out while there is no DSN key to send with', async () => {
    request.mockImplementation(async () => ({ keys: [] }))
    render(
      <QueryClientProvider client={new QueryClient()}>
        <AppInstallationPage org="acme" site="desktop" orgId={1} siteId={19} publicId="6quqxuelthfz" timezone="UTC" />
      </QueryClientProvider>,
    )
    expect(await screen.findByRole('button', { name: 'Create DSN' })).toBeInTheDocument()
    expect(screen.queryByText('Check it works')).not.toBeInTheDocument()
  })

  it('creates the first DSN in one click, says when that fails, and then shows the DSN', async () => {
    let created = false
    let refuse = true
    request.mockImplementation(async (method: string, path: string) => {
      if (!path.endsWith('/app/dsn-keys')) return { keys: [] }
      if (method === 'GET') return { keys: created ? [dsnKey] : [] }
      if (refuse) throw new Error('you may not create keys')
      created = true
      return dsnKey
    })
    render(
      <QueryClientProvider client={new QueryClient()}>
        <AppInstallationPage org="acme" site="desktop" orgId={1} siteId={19} publicId="6quqxuelthfz" timezone="UTC" />
      </QueryClientProvider>,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Create DSN' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('you may not create keys')
    refuse = false
    fireEvent.click(screen.getByRole('button', { name: 'Create DSN' }))
    expect(await screen.findByLabelText('DSN')).toHaveValue(dsnKey.dsn)
    expect(request).toHaveBeenCalledWith('POST', '/api/private/sites/19/app/dsn-keys', { orgId: 1, body: { label: '', allowed_origins: [] } })
    expect(screen.queryByRole('button', { name: 'Create DSN' })).not.toBeInTheDocument()
    await waitFor(() => expect(screen.getByRole('heading', { name: 'Keys and endpoints' })).toHaveFocus())
  })

  it.each(['Create DSN', 'Create key'])('makes one DSN from two clicks without a pause: %s', async (name) => {
    let keys: unknown[] = []
    let answer = () => {}
    request.mockImplementation(async (method: string, path: string) => {
      if (!path.endsWith('/app/dsn-keys')) return { keys: [] }
      if (method === 'GET') return { keys }
      await new Promise<void>((resolve) => { answer = resolve })
      keys = [dsnKey]
      return dsnKey
    })
    render(
      <QueryClientProvider client={new QueryClient()}>
        <AppInstallationPage org="acme" site="desktop" orgId={1} siteId={19} publicId="6quqxuelthfz" timezone="UTC" />
      </QueryClientProvider>,
    )
    if (name === 'Create key') fireEvent.click(await screen.findByRole('button', { name: 'Create a DSN key' }))
    const button = await screen.findByRole('button', { name })
    // In one batch, so that nothing is drawn between the two.
    act(() => { button.click(); button.click() })
    await waitFor(() => expect(button).toBeDisabled())
    answer()
    expect(await screen.findByLabelText('DSN')).toHaveValue(dsnKey.dsn)
    expect(request.mock.calls.filter(([method]) => method === 'POST')).toHaveLength(1)
  })

  it('restarts the first-report check when the app changes', async () => {
    const client = new QueryClient()
    const page = (siteId: number, publicId: string) => (
      <QueryClientProvider client={client}>
        <AppInstallationPage org="acme" site="desktop" orgId={1} siteId={siteId} publicId={publicId} timezone="UTC" />
      </QueryClientProvider>
    )
    mounts.count = 0
    const { rerender } = render(page(19, 'appone000001'))
    rerender(page(19, 'appone000001'))
    fireEvent.click(await screen.findByText('Check it works'))
    expect(await screen.findByText(/check for appone000001/)).toBeInTheDocument()
    expect(mounts.count).toBe(1)
    rerender(page(20, 'apptwo000002'))
    fireEvent.click(await screen.findByText('Check it works'))
    expect(await screen.findByText(/check for apptwo000002/)).toBeInTheDocument()
    expect(mounts.count).toBe(2)
  })

  it('creates a key with allowed origins and revokes after confirming', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <AppInstallationPage org="acme" site="desktop" orgId={1} siteId={19} publicId="6quqxuelthfz" timezone="UTC" />
      </QueryClientProvider>,
    )
    await screen.findByLabelText('DSN')
    fireEvent.click(screen.getByRole('button', { name: 'Create a DSN key' }))
    fireEvent.change(screen.getByLabelText('Label (optional)'), { target: { value: 'Staging' } })
    fireEvent.change(screen.getByLabelText('Allowed origins (optional)'), { target: { value: 'https://a.example.com\nhttps://b.example.com' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create key' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('POST', '/api/private/sites/19/app/dsn-keys', { orgId: 1, body: { label: 'Staging', allowed_origins: ['https://a.example.com', 'https://b.example.com'] } }))
    fireEvent.click(await screen.findByRole('button', { name: 'Manage DSNs' }))
    fireEvent.click(screen.getByRole('button', { name: 'Revoke key aaaaaaaa' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Revoke key' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('DELETE', '/api/private/sites/19/app/dsn-keys/aaaaaaaa', { orgId: 1 }))
  })

  it("edits a key's allowed origins and shows the server error on a rejected edit", async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <AppInstallationPage org="acme" site="desktop" orgId={1} siteId={19} publicId="6quqxuelthfz" timezone="UTC" />
      </QueryClientProvider>,
    )
    await screen.findByLabelText('DSN')
    fireEvent.click(screen.getByRole('button', { name: 'Manage DSNs' }))
    fireEvent.click(screen.getByRole('button', { name: 'Edit origins for key aaaaaaaa' }))
    const box = screen.getByLabelText('Allowed origins for key aaaaaaaa')
    expect(box).toHaveValue('https://app.example.com')
    fireEvent.change(box, { target: { value: 'https://a.example.com, https://b.example.com' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save origins' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('PATCH', '/api/private/sites/19/app/dsn-keys/aaaaaaaa', { orgId: 1, body: { allowed_origins: ['https://a.example.com', 'https://b.example.com'] } }))
    await waitFor(() => expect(screen.queryByLabelText('Allowed origins for key aaaaaaaa')).not.toBeInTheDocument())

    request.mockImplementation(async (method: string, path: string) => {
      if (method === 'PATCH') throw new Error('allowed_origins must be at most 20 scheme://host[:port] origins')
      if (path.endsWith('/app/dsn-keys')) return { keys: [dsnKey] }
      return { keys: [] }
    })
    fireEvent.click(screen.getByRole('button', { name: 'Edit origins for key aaaaaaaa' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save origins' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('allowed_origins must be at most 20')
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByLabelText('Allowed origins for key aaaaaaaa')).not.toBeInTheDocument()
  })

  it('shows the OTLP endpoint and key beside the DSN with the tracing instructions', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <AppInstallationPage org="acme" site="desktop" orgId={1} siteId={19} publicId="6quqxuelthfz" timezone="UTC" />
      </QueryClientProvider>,
    )
    expect(await screen.findByLabelText('OTLP key')).toHaveValue(dsnKey.public_key)
    expect(screen.getByLabelText('OTLP endpoint')).toHaveValue(`${window.location.origin}/api/19/otlp`)
    expect(screen.getByRole('button', { name: 'Copy OTLP URL' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Copy OTLP key' })).toBeInTheDocument()
    expect(screen.getByText(/^OpenTelemetry: set/).parentElement).toHaveTextContent(
      `OpenTelemetry: set OTEL_EXPORTER_OTLP_ENDPOINT to this URL and OTEL_EXPORTER_OTLP_HEADERS to authorization=Bearer ${dsnKey.public_key}. Sentry SDKs: set tracesSampleRate to send transactions.`,
    )
  })

  it('shows Sentry logs without the option that JavaScript 11 removed, and names the versions that need it', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <AppInstallationPage org="acme" site="desktop" orgId={1} siteId={19} publicId="6quqxuelthfz" timezone="UTC" />
      </QueryClientProvider>,
    )
    const code = screen.getByRole('group', { name: 'Sentry logs example' })
    expect(code).toHaveTextContent('Sentry.logger.info("Order created", { plan: "pro" });')
    expect(code).toHaveTextContent('sentry_sdk.logger.info("Order created", attributes={"plan": "pro"})')
    expect(screen.getByText('enableLogs: true').closest('li')).toHaveTextContent('JavaScript before 10.71.0: enableLogs: true')
    expect(screen.getByText('enable_logs=True').closest('li')).toHaveTextContent('Python before 2.68.0: enable_logs=True')
    for (const snippet of [sentryLogsSnippet, ...sdkSnippets('https://k@h/1').map((sdk) => sdk.code), ...tracingSnippets().map((item) => item.code)]) expect(snippet).not.toMatch(/enable_?logs/i)
  })

  it('adds the tracing integration that browsers need and Node does not have', () => {
    const code = (value: string) => tracingSnippets().find((item) => item.value === value)!.code
    expect(code('browser')).toContain('integrations: [Sentry.browserTracingIntegration()]')
    expect(code('node')).not.toContain('browserTracingIntegration')
  })

  it('builds the OTLP URL and environment snippet', () => {
    expect(otlpEndpoint('https://app.example.com', 19)).toBe('https://app.example.com/api/19/otlp')
    expect(otelEnvSnippet('https://app.example.com/api/19/otlp', 'k')).toContain('OTEL_EXPORTER_OTLP_HEADERS=authorization=Bearer k')
    expect(tracingSnippets().every((item) => item.code.toLowerCase().includes('sample'))).toBe(true)
  })

  it('lists a snippet for every supported SDK', () => {
    expect(sdkSnippets('https://k@h/1').map((sdk) => sdk.value)).toEqual(['browser', 'react', 'node', 'electron', 'python', 'go', 'php', 'java', 'dotnet', 'ruby', 'android', 'cocoa'])
    for (const sdk of sdkSnippets('https://k@h/1')) {
      expect(sdk.code).toContain('https://k@h/1')
      expect(sdk.code).toContain('my-app@1.0.0')
    }
  })

  it('writes the names of PHP with single backslashes and ends the server languages with a test error', () => {
    const code = (value: string) => sdkSnippets('https://k@h/1').find((sdk) => sdk.value === value)!.code
    expect(code('php')).toContain("\\Sentry\\init([\n    'dsn' => 'https://k@h/1',")
    for (const value of ['react', 'php', 'java', 'dotnet']) expect(code(value).split('\n').at(-1)).toMatch(/captureException.*Test error/i)
    // PHP prints a file without the tag; Ruby records a stack only for an error that was raised.
    expect(code('php')).toMatch(/^<\?php\n/)
    expect(code('ruby')).toContain("raise 'Test error'\nrescue => error\n  Sentry.capture_exception(error)")
  })
})
