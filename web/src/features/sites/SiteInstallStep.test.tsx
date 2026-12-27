import '@testing-library/jest-dom/vitest'

import { QueryClient } from '@tanstack/react-query'
import { act, cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest, copyText } = vi.hoisted(() => ({ privateRequest: vi.fn(), copyText: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))
vi.mock('@/lib/clipboard', () => ({ copyText }))

import { renderWithRouter } from '@/features/onboarding/testUtils'

import { markCreated } from './justCreated'
import { installPollInterval, SiteInstallStep } from './SiteInstallStep'

const snippet = { snippet: '<script defer data-site="pub_1" src="https://stats.example.com/js/script.js"></script>', full_snippet: '' }
let installStatus: 'waiting' | 'receiving' = 'waiting'

function mount() {
  return renderWithRouter(
    <SiteInstallStep orgId={1} siteId={7} publicId="pub_1" dashboardHref="/app/acme/example" />,
    new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  )
}

beforeEach(() => {
  installStatus = 'waiting'
  copyText.mockResolvedValue(true)
  privateRequest.mockImplementation((_method: string, path: string) =>
    Promise.resolve(path.endsWith('/snippet') ? snippet : { id: 7, install_status: installStatus }))
})
afterEach(() => { cleanup(); vi.useRealTimers(); vi.clearAllMocks() })

describe('SiteInstallStep', () => {
  it('shows framework tabs and switches the snippet', async () => {
    await mount()
    const tabs = await screen.findByRole('tablist', { name: 'Installation method' })
    expect(Array.from(tabs.querySelectorAll('[role=tab]')).map((tab) => tab.textContent)).toEqual(
      expect.arrayContaining(['HTML', 'Next.js', 'Astro', 'WordPress', 'Google Tag Manager']),
    )
    expect(await screen.findByLabelText('HTML snippet')).toHaveTextContent('data-site="pub_1"')
    const panel = screen.getByRole('tabpanel')
    expect(panel).toHaveTextContent('visits from localhost and automated browsers don’t count')
    expect(panel).toHaveTextContent('allow localhost in the project’s domains, add data-allow-localhost')
    expect(screen.getByLabelText('HTML snippet')).not.toHaveTextContent('data-allow-localhost')
    fireEvent.click(screen.getByRole('tab', { name: 'Next.js' }))
    expect(panel).toHaveTextContent('regular browser')
    expect(screen.getByLabelText('Next.js snippet')).toBeInTheDocument()
    expect(screen.getByLabelText('Next.js install command')).toHaveTextContent('npm install @supermetry/nextjs')
  })

  it('uses the configured paths from the snippet response for Next.js', async () => {
    const custom = { ...snippet, snippet: snippet.snippet.replace('/js/script.js', '/a/pub_1.js'), tracker_path: '/a/t.js', event_path: '/a/e' }
    privateRequest.mockImplementation((_method: string, path: string) =>
      Promise.resolve(path.endsWith('/snippet') ? custom : { id: 7, install_status: 'waiting' }))
    await mount()
    fireEvent.click(await screen.findByRole('tab', { name: 'Next.js' }))
    const code = screen.getByLabelText('Next.js snippet')
    expect(code).toHaveTextContent('src="https://stats.example.com/a/pub_1.js"')
    expect(code).toHaveTextContent('api="https://stats.example.com/a/e"')
  })

  it('copies the snippet and announces it in a live region', async () => {
    await mount()
    fireEvent.click(await screen.findByRole('button', { name: 'Copy snippet' }))
    await act(async () => { await Promise.resolve() })
    expect(copyText).toHaveBeenCalledWith(expect.stringContaining('data-site="pub_1"'))
    const live = (await screen.findAllByText('Copied'))[0]
    expect(live).toHaveAttribute('role', 'status')
    expect(live).toHaveAttribute('aria-live', 'polite')
  })

  it('polls while waiting, then turns into a success state and stops', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    await mount()
    expect(await screen.findByText('Waiting for the first event…')).toBeInTheDocument()
    expect(screen.getByRole('status', { name: 'Installation status' })).toHaveAttribute('aria-live', 'polite')
    const statusCalls = () => privateRequest.mock.calls.filter(([, path]) => path === '/api/private/sites/7').length
    expect(statusCalls()).toBe(1)

    installStatus = 'receiving'
    await act(async () => { await vi.advanceTimersByTimeAsync(3_100) })
    expect(statusCalls()).toBe(2)
    expect(await screen.findByText('First event received')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Go to dashboard' })).toHaveAttribute('href', '/app/acme/example')

    await act(async () => { await vi.advanceTimersByTimeAsync(10_000) })
    expect(statusCalls()).toBe(2)
  })

  it('says that a snippet from localhost works only on this computer, unless the website runs there, too', async () => {
    const local = { snippet: snippet.snippet.replace('https://stats.example.com', 'http://localhost:8787'), full_snippet: '' }
    let hosts = ['example.com']
    let current = local
    privateRequest.mockImplementation((_method: string, path: string) =>
      Promise.resolve(path.endsWith('/snippet') ? current : { id: 7, install_status: 'waiting', allowed_hosts: hosts }))
    const name = 'This snippet works only on this computer'
    await mount()
    const notice = await screen.findByRole('complementary', { name })
    expect(notice).toHaveTextContent('localhost:8787')
    expect(notice).toHaveTextContent('SUPERMETRY_BASE_URL')
    expect(notice.querySelector('a')).toHaveAttribute('href', 'https://github.com/velixio/supermetry#going-live')

    cleanup()
    hosts = ['localhost']
    await mount()
    expect(await screen.findByLabelText('HTML snippet')).toHaveTextContent('localhost:8787')
    expect(screen.queryByRole('complementary', { name })).not.toBeInTheDocument()

    cleanup()
    hosts = ['example.com']
    current = snippet
    await mount()
    expect(await screen.findByLabelText('HTML snippet')).toHaveTextContent('stats.example.com')
    expect(screen.queryByRole('complementary', { name })).not.toBeInTheDocument()
  })

  it.each([
    ['192.168.1.5:8787', ['example.com'], true],
    ['nas:8787', ['example.com'], true],
    ['192.168.1.5:8787', ['intranet'], false],
    ['192.168.1.5:8787', ['192.168.1.5'], false],
    ['192.168.1.5:8787', ['example.com', 'localhost'], false],
    ['192.168.1.5:8787', [], false],
  ])('says that a snippet from %s works only in the own network, if the website %j is a public one: %s', async (host, allowed_hosts, shown) => {
    privateRequest.mockImplementation((_method: string, path: string) => Promise.resolve(path.endsWith('/snippet')
      ? { snippet: snippet.snippet.replace('https://stats.example.com', `http://${host}`), full_snippet: '' }
      : { id: 7, install_status: 'waiting', allowed_hosts }))
    await mount()
    expect(await screen.findByLabelText('HTML snippet')).toHaveTextContent(host)
    const notice = screen.queryByRole('complementary', { name: 'This snippet works only in your own network' })
    if (shown) expect(notice).toHaveTextContent(host)
    else expect(notice).not.toBeInTheDocument()
  })

  it('names the common causes while nothing has arrived, and links to the domains', async () => {
    await renderWithRouter(
      <SiteInstallStep orgId={1} siteId={7} publicId="pub_1" dashboardHref="/app/acme/example" domainsHref="/app/acme/example/settings/general" />,
      new QueryClient({ defaultOptions: { queries: { retry: false } } }),
    )
    const tips = (await screen.findByText('No events yet? Common causes')).closest('details')!
    expect(tips).toHaveTextContent('localhost')
    expect(tips).toHaveTextContent('Global Privacy Control')
    expect(tips.querySelector('a')).toHaveAttribute('href', '/app/acme/example/settings/general')

    cleanup()
    installStatus = 'receiving'
    await mount()
    expect(await screen.findByText('First event received')).toBeInTheDocument()
    expect(screen.queryByText('No events yet? Common causes')).not.toBeInTheDocument()
  })

  it('polls only until an event is in', () => {
    expect(installPollInterval(undefined)).toBe(3_000)
    expect(installPollInterval('waiting')).toBe(3_000)
    expect(installPollInterval('receiving')).toBe(false)
    expect(installPollInterval('quiet')).toBe(false)
  })

  it('takes the focus after the project was created, not on a later visit', async () => {
    markCreated(7)
    await mount()
    expect(await screen.findByRole('heading', { name: 'Install the tracker' })).toHaveFocus()
    cleanup()
    await mount()
    expect(await screen.findByRole('heading', { name: 'Install the tracker' })).not.toHaveFocus()
  })
})
