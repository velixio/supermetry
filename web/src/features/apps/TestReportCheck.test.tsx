import '@testing-library/jest-dom/vitest'

import { act, cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest, copyText } = vi.hoisted(() => ({ privateRequest: vi.fn(), copyText: vi.fn() }))
vi.mock('@/lib/clipboard', () => ({ copyText }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))

import { TestReportCheck, testErrorSnippet, testReportSnippet } from './TestReportCheck'
import { renderWithQuery } from './testing'

const overview = (events: number) => ({ events, crashes: 0, new_issues: 0, regressed_issues: 0, crash_free_users: null, crash_free_sessions: null, series: [] })
const calls = () => privateRequest.mock.calls.filter(([, path]) => String(path).includes('/overview')).length

describe('TestReportCheck', () => {
  beforeEach(() => { vi.useFakeTimers(); vi.clearAllMocks() })
  afterEach(() => { cleanup(); vi.useRealTimers() })

  it('builds a curl snippet with the app id and a placeholder key', () => {
    const snippet = testReportSnippet('https://sm.example', 'pub7')
    expect(snippet).toContain('curl --request POST https://sm.example/api/public/v1/app-events')
    expect(snippet).toContain("'X-Supermetry-Key: <your key>'")
    expect(snippet).toContain('"site":"pub7"')
    expect(snippet).toContain('"kind":"error"')
  })

  it('sends a test error to the store address of the DSN, also under a path', () => {
    const snippet = testErrorSnippet('https://abc123@sm.example:8443/19')
    expect(snippet).toContain("curl --request POST 'https://sm.example:8443/api/19/store/?sentry_version=7&sentry_key=abc123'")
    // The server takes "curl/8" for a crawler and drops the event.
    expect(snippet).toContain("--user-agent 'supermetry-setup/1'")
    expect(JSON.parse(snippet.split("--data '")[1].slice(0, -1))).toMatchObject({ level: 'error', exception: { values: [{ type: 'SetupCheck' }] } })
    expect(testErrorSnippet('http://k@sm.example/stats/19')).toContain('http://sm.example/stats/api/19/store/?')
  })

  it('needs no other key than the DSN where that is known', async () => {
    privateRequest.mockResolvedValue(overview(0))
    renderWithQuery(<TestReportCheck appId="pub7" siteId={7} timezone="UTC" dsn="https://abc123@sm.example/7" />)
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    const steps = screen.getByRole('list', { name: 'Setup steps' })
    expect(steps).toHaveTextContent('1. Add the DSN and the release to your app.')
    expect(steps).toHaveTextContent('sentry_key=abc123')
    expect(steps).not.toHaveTextContent('<your key>')
  })

  it('gives each copied command an event ID of its own, so that a second run is not dropped as a repetition', async () => {
    copyText.mockResolvedValue(true)
    privateRequest.mockResolvedValue(overview(0))
    renderWithQuery(<TestReportCheck appId="pub7" siteId={7} timezone="UTC" dsn="https://abc123@sm.example/7" />)
    for (let round = 0; round < 2; round++) {
      fireEvent.click(screen.getByRole('button', { name: /copy/i }))
      await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    }
    const ids = copyText.mock.calls.map(([text]) => /"event_id":"([0-9a-f]{32})"/.exec(text)?.[1])
    expect(ids[0]).toBeTruthy()
    expect(ids[1]).toBeTruthy()
    expect(ids[0]).not.toBe(ids[1])
  })

  it('lists the three steps and polls every 5 seconds until a report arrives', async () => {
    privateRequest.mockResolvedValue(overview(0))
    renderWithQuery(<TestReportCheck appId="pub7" siteId={7} timezone="UTC" origin="https://sm.example" />)
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.getByText(/Add the key to your build/)).toBeInTheDocument()
    expect(screen.getByText(/Send a test report/)).toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('Waiting for first report…')
    const before = calls()
    await act(async () => { await vi.advanceTimersByTimeAsync(5000) })
    expect(calls()).toBe(before + 1)
    privateRequest.mockResolvedValue(overview(1))
    await act(async () => { await vi.advanceTimersByTimeAsync(5000) })
    await act(async () => { await vi.advanceTimersByTimeAsync(10) })
    expect(screen.getByRole('status')).toHaveTextContent('First report received')
    expect(screen.getByRole('status')).toHaveAttribute('data-state', 'received')
    const settled = calls()
    await act(async () => { await vi.advanceTimersByTimeAsync(20000) })
    expect(calls()).toBe(settled)
  })

  it('says when the snippet could not be copied', async () => {
    copyText.mockResolvedValue(false)
    privateRequest.mockResolvedValue(overview(0))
    renderWithQuery(<TestReportCheck appId="pub7" siteId={7} timezone="UTC" origin="https://sm.example" />)
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    fireEvent.click(screen.getByRole('button', { name: /copy/i }))
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(screen.getByText('Select the text and press Ctrl+C to copy.')).toHaveAttribute('role', 'status')
  })

  it('stops polling after two minutes', async () => {
    privateRequest.mockResolvedValue(overview(0))
    renderWithQuery(<TestReportCheck appId="pub7" siteId={7} timezone="UTC" origin="https://sm.example" />)
    await act(async () => { await vi.advanceTimersByTimeAsync(121_000) })
    expect(screen.getByRole('status')).toHaveTextContent('No report yet')
    const settled = calls()
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    expect(calls()).toBe(settled)
  })
})
