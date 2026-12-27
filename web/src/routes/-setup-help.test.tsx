import '@testing-library/jest-dom/vitest'

import { readFileSync } from 'node:fs'

import { QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { queryClient } from '@/lib/queryClient'
import { en } from '@/messages/en'
import { routePagesAuth } from '@/messages/routePagesAuth'
import { routeTree } from '@/routeTree.gen'

import { setupLinkCommands } from '@/features/auth/SetupHelp'

const { copyText } = vi.hoisted(() => ({ copyText: vi.fn(async () => true) }))
vi.mock('@/lib/clipboard', () => ({ copyText }))

const t = routePagesAuth.setupHelp
let requested: string[] = []

type Config = { setup_required: boolean; signup?: 'open' | 'invite'; managed?: boolean }

/** `config: null` makes the config request fail. */
function open(path: string, config: Config | null, status = () => 200) {
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const pathname = new URL(input instanceof Request ? input.url : String(input), window.location.origin).pathname
    requested.push(pathname)
    if (pathname === '/api/private/auth/config') return config ? json({ signup: 'invite', homepage_url: '/', ...config }) : json({}, 503)
    if (pathname === '/api/private/setup/status') return json({ available: true }, status())
    if (pathname === '/api/private/setup') return json({ title: 'Bad request', detail: 'setup is invalid or has already completed' }, 400)
    return json({}, 401)
  }))
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [path] }) })
  render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>)
}

const configLoaded = () => waitFor(() => expect(requested).toContain('/api/private/auth/config'))
const helpHeading = () => screen.findByRole('heading', { level: 1, name: t.title })
const noHelp = () => {
  expect(screen.queryByText(t.title)).not.toBeInTheDocument()
  expect(screen.queryByText(t.findLink)).not.toBeInTheDocument()
}

beforeEach(() => {
  requested = []
  queryClient.clear()
  window.scrollTo = vi.fn()
})
afterEach(() => {
  cleanup()
  copyText.mockClear()
  vi.unstubAllGlobals()
})

const unchanged: [string, Config | null][] = [
  ['setup is not required', { setup_required: false }],
  ['the instance is managed', { setup_required: true, managed: true }],
  ['the config request fails', null],
]

it('retries the same setup link after a temporary outage without calling it invalid', async () => {
  let status = 503
  open('/setup?token=example', null, () => status)
  expect(await screen.findByRole('alert')).toHaveTextContent('We could not check whether setup is available.')
  expect(screen.queryByText(en.auth.invalidToken)).not.toBeInTheDocument()
  expect(screen.queryByRole('button', { name: /complete setup/i })).not.toBeInTheDocument()
  status = 200
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
  expect(await screen.findByRole('button', { name: /complete setup/i })).toBeVisible()
})

describe('setup help on the login page', () => {
  it('replaces the form with platform-specific commands when the server has no account', async () => {
    open('/login', { setup_required: true, managed: false })
    expect(await helpHeading()).toBeVisible()
    expect(screen.queryByLabelText(en.auth.password)).not.toBeInTheDocument()
    expect(screen.getByRole('region', { name: 'Docker Compose on Windows (PowerShell)' }).querySelector('code')).toHaveTextContent(
      /^docker compose logs --no-log-prefix supermetry \| Select-String -SimpleMatch 'setup\?token=' \| Select-Object -Last 1$/,
    )
    expect(screen.getByRole('region', { name: 'Docker Compose on Linux' })).toHaveTextContent("sudo docker compose logs --no-log-prefix supermetry | grep 'setup?token=' | tail -n 1")
    expect(screen.getByRole('region', { name: 'Docker Compose on macOS' }).querySelector('code')).toHaveTextContent(/^docker compose/)
    for (const { name, command } of setupLinkCommands()) {
      const block = screen.getByRole('region', { name })
      expect(within(block).getByText(command).closest('pre')).toHaveAttribute('dir', 'ltr')
      fireEvent.click(within(block).getByRole('button', { name: `Copy ${name}` }))
      expect(copyText).toHaveBeenLastCalledWith(command)
      await waitFor(() => expect(within(block).getByRole('status')).toHaveTextContent('Copied'))
    }
  })

  it('says how to copy by hand when the clipboard is unavailable', async () => {
    copyText.mockResolvedValueOnce(false)
    open('/login', { setup_required: true })
    await helpHeading()
    const block = screen.getByRole('region', { name: 'systemd' })
    fireEvent.click(within(block).getByRole('button'))
    await waitFor(() => expect(within(block).getByRole('status')).toHaveTextContent(/Ctrl\+C/))
  })

  it.each(unchanged)('keeps the sign-in form when %s', async (_, config) => {
    open('/login', config)
    expect(await screen.findByRole('button', { name: en.auth.signIn })).toBeVisible()
    await configLoaded()
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(screen.getByRole('button', { name: en.auth.signIn })).toBeVisible()
    noHelp()
  })
})

describe('setup help on the setup page', () => {
  it('shows the help without a token', async () => {
    open('/setup', { setup_required: true })
    expect(await helpHeading()).toBeVisible()
  })

  it.each(unchanged)('keeps the invalid link message when %s', async (_, config) => {
    open('/setup', config)
    expect(await screen.findByRole('alert')).toHaveTextContent(en.auth.invalidToken)
    noHelp()
  })

  async function submitOldToken() {
    fireEvent.submit((await screen.findByRole('button', { name: en.auth.completeSetup })).closest('form')!)
    expect(await screen.findByText(en.auth.invalidToken)).toBeVisible()
  }

  it('links to the help when the token is from before a restart', async () => {
    open('/setup?token=old', { setup_required: true })
    await submitOldToken()
    expect(await screen.findByRole('link', { name: t.findLink })).toHaveAttribute('href', '/login')
  })

  it.each(unchanged)('adds no link to the token error when %s', async (_, config) => {
    open('/setup?token=old', config)
    await submitOldToken()
    await configLoaded()
    await new Promise((resolve) => setTimeout(resolve, 20))
    noHelp()
  })
})

describe('setup help on the signup page', () => {
  it('replaces the invite-only message', async () => {
    open('/signup', { setup_required: true })
    expect(await helpHeading()).toBeVisible()
    expect(screen.queryByText(en.auth.inviteOnly)).not.toBeInTheDocument()
  })

  it('replaces the form when sign-up is open', async () => {
    open('/signup', { setup_required: true, signup: 'open' })
    expect(await helpHeading()).toBeVisible()
    expect(screen.queryByRole('button', { name: en.auth.createAccount })).not.toBeInTheDocument()
  })

  it.each(unchanged.slice(0, 2))('stays invite-only when %s', async (_, config) => {
    open('/signup', config)
    expect(await screen.findByText(en.auth.inviteOnly)).toBeVisible()
    noHelp()
  })

  it('offers a retry when the config request fails', async () => {
    open('/signup', null)
    expect(await screen.findByRole('alert')).toBeVisible()
    noHelp()
  })
})

describe('setup finished in another tab', () => {
  it.each(['/login', '/signup', '/setup'])('brings the sign-in form back on %s', async (path) => {
    const config: Config = { setup_required: true }
    open(path, config)
    await helpHeading()
    config.setup_required = false
    fireEvent.focus(window)
    // The sign-in route may load its code first, which takes longer on a busy machine.
    expect(await screen.findByRole('button', { name: en.auth.signIn }, { timeout: 5_000 })).toBeVisible()
    expect(screen.getByLabelText(en.auth.password)).toBeInTheDocument()
    noHelp()
  })

  it('notices an account created before the help appeared', async () => {
    const config: Config = { setup_required: true }
    open('/login', config)
    const answer = globalThis.fetch
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const response = await answer(input)
      if (requested.includes('/api/private/auth/config')) config.setup_required = false
      return response
    }))
    await waitFor(() => expect(requested.filter((path) => path === '/api/private/auth/config')).toHaveLength(2))
    expect(await screen.findByRole('button', { name: en.auth.signIn })).toBeVisible()
    noHelp()
  })

  it('keeps the help while the server still has no account or cannot be asked', async () => {
    const config: Config = { setup_required: true }
    open('/login', config)
    await helpHeading()
    const answer = globalThis.fetch
    for (const next of [answer, vi.fn(async () => { throw new TypeError('offline') })]) {
      vi.stubGlobal('fetch', next)
      const calls = vi.mocked(next).mock.calls.length
      fireEvent(document, new Event('visibilitychange'))
      await waitFor(() => expect(vi.mocked(next).mock.calls.length).toBeGreaterThan(calls))
      await new Promise((resolve) => setTimeout(resolve, 20))
      expect(screen.getByRole('heading', { level: 1, name: t.title })).toBeVisible()
    }
  })
})

// The commands name things that live elsewhere in the repository; fail here when one of them is renamed.
describe('setup link commands', () => {
  const repo = (path: string) => readFileSync(`../${path}`, 'utf8')

  it('match the printed link, the Compose services and the systemd unit', () => {
    expect(repo('internal/platform/auth/setup.go')).toContain('"/setup?token="')
    expect(repo('deploy/supermetry.service')).toContain('ExecStart=/opt/supermetry/current/supermetry')
    for (const file of ['deploy/docker-compose.yml', 'internal/installer/templates/docker-compose.yml.tmpl']) {
      expect(repo(file)).toMatch(/^services:\n {2}supermetry:$/m)
    }
  })
})
