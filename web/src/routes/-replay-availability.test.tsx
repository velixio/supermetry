import '@testing-library/jest-dom/vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { availability, me, replayList } = vi.hoisted(() => ({ availability: vi.fn(), me: vi.fn(), replayList: vi.fn() }))
vi.mock('@tanstack/react-router', () => ({
  createFileRoute: () => (options: { component: () => React.ReactNode }) => ({
    options,
    useParams: () => ({ org: 'acme', site: 'example', id: '123' }),
    useSearch: () => ({ period: '7d', compare: 'off', page: 1 }),
    useNavigate: () => vi.fn(),
  }),
}))
vi.mock('./app.$org', () => ({ useMe: me }))
vi.mock('@/components/replay/api', () => ({ useReplayAvailability: availability }))
vi.mock('@/features/replays/ReplaysPage', () => ({ ReplaysPage: replayList }))
vi.mock('@/components/replay/ReplayPlayerPage', () => ({ ReplayPlayerPage: () => <div>Historical replay player</div> }))
vi.mock('@/components/replay/ReplaySettingsPage', () => ({ ReplaySettingsPage: () => <div>Replay settings form</div> }))
vi.mock('@/components/DatePicker', () => ({ DatePicker: () => null }))
import { Route as ListRoute } from './app.$org.$site.replays.index'
import { Route as DetailRoute } from './app.$org.$site.replays.$id'
import { Route as SettingsRoute } from './app.$org.$site.settings.replay'

const routes = [
  ['list', ListRoute.options.component!, 'Historical replay list'],
  ['detail', DetailRoute.options.component!, 'Historical replay player'],
] as const

afterEach(cleanup)
beforeEach(() => {
  replayList.mockReset().mockReturnValue(<div>Historical replay list</div>)
  me.mockReturnValue({ data: { memberships: [{ org: { slug: 'acme' }, role: 'owner', effective_capabilities: ['replay.read'], sites: [{ id: 7, slug: 'example', timezone: 'UTC' }] }] } })
  availability.mockReturnValue({ enabled: false, isPending: false, isError: false, data: { enabled: false, instance_enabled: true, configured_enabled: false, restrictions: ['project_replay_disabled'] }, refetch: vi.fn() })
})

it('tells users what to check before opening settings if server permission is unknown', () => {
  availability.mockReturnValue({ isPending: false, data: { enabled: false } })
  const List = ListRoute.options.component!
  render(<List />)
  expect(replayList.mock.calls[0][0].offReason).toBe('Ask the server administrator to check that SUPERMETRY_REPLAY_ENABLED=true and restart the server after any change.')
})

it.each([...routes, ['settings', SettingsRoute.options.component!, 'Replay settings form'] as const])('explains hidden replay on the %s route', (_, Component, content) => {
  me().data.memberships[0].replay_visible = false
  render(<Component />)
  expect(screen.getByRole('status')).toHaveTextContent('Session replay is switched off in the dashboard.')
  expect(screen.queryByText(content)).not.toBeInTheDocument()
})

describe.each(routes)('replay %s route', (_name, Component, history) => {
  it('retains historical access with an explicit project recording-off notice', () => {
    render(<Component />)
    expect(screen.getByText(history)).toBeVisible()
    expect(screen.getByRole('heading', { name: 'Recording is off' })).toBeVisible()
    expect(screen.getByText(/This project has not opted in/)).toBeVisible()
    expect(screen.getByRole('link', { name: 'Replay settings' })).toHaveAttribute('href', '/app/acme/example/settings/replay')
  })
  it('explains instance-disabled capture without hiding history', () => {
    availability.mockReturnValue({ enabled: false, isPending: false, data: { enabled: false, instance_enabled: false, configured_enabled: true, restrictions: ['instance_replay_disabled'] } })
    render(<Component />)
    expect(screen.getByText(history)).toBeVisible()
    expect(screen.getByText(/The instance does not permit new recording.*SUPERMETRY_REPLAY_ENABLED=true/)).toBeVisible()
    expect(screen.getByText(/The instance does not permit new recording/)).toBeVisible()
  })
  it.each([
    ['project_consent_never', 'Consent is set to "Never record", so nothing is recorded.'],
    ['sample_rate_zero', 'The sample rate is 0%, so nothing is recorded.'],
  ])('says that recording is off when nobody is to be recorded: %s', (restriction, text) => {
    availability.mockReturnValue({ enabled: false, isPending: false, data: { enabled: false, instance_enabled: true, configured_enabled: true, restrictions: [restriction] } })
    render(<Component />)
    expect(screen.getByText(history)).toBeVisible()
    expect(screen.getByRole('heading', { name: 'Recording is off' })).toBeVisible()
    expect(screen.getByText(text)).toBeVisible()
  })
  it('does not show a recording notice for the effective enabled state', () => {
    availability.mockReturnValue({ enabled: true, isPending: false, data: { enabled: true, instance_enabled: true, configured_enabled: true, restrictions: [] } })
    render(<Component />)
    expect(screen.getByText(history)).toBeVisible()
    expect(screen.queryByRole('complementary', { name: 'Recording status' })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Replay settings' })).not.toBeInTheDocument()
  })
  it('shows the loading state instead of a blank route', () => {
    availability.mockReturnValue({ enabled: false, isPending: true, data: undefined })
    render(<Component />)
    expect(screen.getByText('Loading recording settings…')).toBeVisible()
    if (_name === 'list') {
      expect(replayList.mock.calls[0][0].offReason).toBeUndefined()
      expect(replayList.mock.calls[0][0].settingsPending).toBe(true)
    }
    expect(screen.getByText(history)).toBeVisible()
  })
  it('shows a meaningful settings error with recovery actions', () => {
    availability.mockReturnValue({ enabled: false, isPending: false, isError: true, error: new Error('Settings unavailable'), refetch: vi.fn() })
    render(<Component />)
    expect(screen.getByText('Recording settings could not be loaded.')).toBeVisible()
    expect(screen.getByText('Settings unavailable')).toBeVisible()
    expect(screen.getByRole('alert')).toHaveClass('max-sm:flex-wrap')
    if (_name === 'list') expect(replayList.mock.calls[0][0].offReason).toContain('SUPERMETRY_REPLAY_ENABLED=true')
    expect(screen.getByRole('button', { name: 'Retry recording settings' })).toBeVisible()
    expect(screen.getByRole('link', { name: 'Replay settings' })).toHaveAttribute('href', '/app/acme/example/settings/replay')
    expect(screen.getByText(history)).toBeVisible()
  })
  it('does not mount historical data without the read grant', () => {
    me.mockReturnValue({ data: { memberships: [{ org: { slug: 'acme' }, role: 'viewer', effective_capabilities: [], sites: [{ id: 7, slug: 'example' }] }] } })
    render(<Component />)
    expect(screen.queryByText(history)).not.toBeInTheDocument()
    expect(availability).toHaveBeenCalledWith(undefined)
  })
})

it('gives the replay settings a page heading', () => {
  const Settings = SettingsRoute.options.component!
  render(<Settings />)
  expect(screen.getByRole('heading', { level: 1, name: 'Replay' })).toBeInTheDocument()
  expect(screen.getByText('Replay settings form')).toBeVisible()
})
