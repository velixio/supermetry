import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { useUpdateStatus, useApplyUpdate, useCheckUpdate, useMe, mutate, checkMutate } = vi.hoisted(() => ({
  useUpdateStatus: vi.fn(), useApplyUpdate: vi.fn(), useCheckUpdate: vi.fn(), useMe: vi.fn(), mutate: vi.fn(), checkMutate: vi.fn(),
}))
vi.mock('./adminApi', () => ({ useUpdateStatus, useApplyUpdate, useCheckUpdate }))
vi.mock('@/lib/me', () => ({ useMe }))

import { AdminUpdatePage } from './AdminUpdatePage'

beforeEach(() => {
  useCheckUpdate.mockReturnValue({ mutate: checkMutate, isPending: false, error: null })
})

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

function available(overrides: Record<string, unknown> = {}) {
  useMe.mockReturnValue({ data: { user: { totp_enabled: true } } })
  useApplyUpdate.mockReturnValue({ mutate, isPending: false, error: null, reset: vi.fn() })
  useUpdateStatus.mockReturnValue({
    data: {
      current_version: '1.2.0', latest_version: '1.3.0', update_available: true,
      release_url: 'https://github.com/velixio/supermetry/releases/tag/v1.3.0',
      published_at: '2026-10-14T08:00:00Z', checked_at: '2026-10-14T09:00:00Z', check_error: null,
      update_supported: true, deployment_mode: 'binary', job: null, ...overrides,
    },
    isPending: false, error: null,
  })
}

describe('AdminUpdatePage', () => {
  it('shows the installed and available versions with the upstream release link', () => {
    available()

    render(<AdminUpdatePage />)

    expect(screen.getByRole('heading', { level: 1, name: 'System update' })).toBeVisible()
    expect(screen.getByText('1.2.0')).toBeVisible()
    expect(screen.getByText('1.3.0')).toBeVisible()
    expect(screen.getByRole('link', { name: 'View release notes' })).toHaveAttribute(
      'href', 'https://github.com/velixio/supermetry/releases/tag/v1.3.0',
    )
    expect(screen.getByText('Binary installation')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Update to 1.3.0' })).toBeVisible()
  })

  it('lists recent updates below the update card, newest first', () => {
    available({
      history: [
        { id: 3, from_version: 'v1.1.0', target_version: 'v1.2.0', deployment_mode: 'binary', status: 'failed', created_at: '2026-10-13T09:00:00Z', updated_at: '2026-10-13T09:02:00Z', finished_at: '2026-10-13T09:02:00Z' },
        { id: 2, from_version: 'v1.0.0', target_version: 'v1.1.0', deployment_mode: 'binary', status: 'complete', created_at: '2026-10-12T09:00:00Z', updated_at: '2026-10-12T09:01:00Z', finished_at: '2026-10-12T09:01:00Z' },
      ],
    })
    render(<AdminUpdatePage />)
    const table = screen.getByRole('table', { name: 'Update history' })
    const rows = within(table).getAllByRole('row').slice(1)
    expect(rows[0]).toHaveTextContent('v1.1.0 → v1.2.0')
    expect(rows[0]).toHaveTextContent('Failed')
    expect(rows[1]).toHaveTextContent('v1.0.0 → v1.1.0')
    expect(rows[1]).toHaveTextContent('Complete')
    const card = screen.getByRole('button', { name: 'Update to 1.3.0' })
    expect(card.compareDocumentPosition(table) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('says so when no update has been run', () => {
    available({ history: [] })
    render(<AdminUpdatePage />)
    expect(screen.getByText('No updates yet.')).toBeVisible()
  })

  it('warns about the brief offline period before the update starts', () => {
    available()
    render(<AdminUpdatePage />)
    fireEvent.click(screen.getByRole('button', { name: 'Update to 1.3.0' }))
    expect(screen.getByRole('dialog')).toHaveTextContent('Offline for a few seconds')
  })

  it('checks for a new release on demand, showing progress while it runs', () => {
    available({ update_available: false, latest_version: '1.2.0' })
    const { rerender } = render(<AdminUpdatePage />)

    fireEvent.click(screen.getByRole('button', { name: 'Check for updates' }))
    expect(checkMutate).toHaveBeenCalledOnce()

    useCheckUpdate.mockReturnValue({ mutate: checkMutate, isPending: true, error: null })
    rerender(<AdminUpdatePage />)
    expect(screen.getByRole('button', { name: 'Checking…' })).toBeDisabled()
  })

  it('requires the password and TOTP before dispatching once', async () => {
    available()
    render(<AdminUpdatePage />)

    fireEvent.click(screen.getByRole('button', { name: 'Update to 1.3.0' }))
    expect(screen.getByRole('dialog', { name: 'Update Supermetry to 1.3.0?' })).toBeVisible()
    fireEvent.change(screen.getByLabelText('Current password'), { target: { value: 'pw-123456789' } })
    fireEvent.change(screen.getByLabelText('Authentication code'), { target: { value: '123456' } })
    expect(screen.getByRole('button', { name: 'Start update' })).toBeEnabled()
    fireEvent.click(screen.getByRole('button', { name: 'Start update' }))

    await waitFor(() => expect(mutate).toHaveBeenCalledOnce())
    expect(mutate).toHaveBeenCalledWith(expect.objectContaining({
      target_version: '1.3.0', password: 'pw-123456789', totp_code: '123456',
      idempotency_key: expect.any(String),
    }), expect.any(Object))
  })

  it('starts the update with a recovery code, and not without a code', async () => {
    available()
    render(<AdminUpdatePage />)
    fireEvent.click(screen.getByRole('button', { name: 'Update to 1.3.0' }))
    expect(screen.getByRole('button', { name: 'Start update' })).toBeDisabled()
    fireEvent.change(screen.getByLabelText('Current password'), { target: { value: 'pw-123456789' } })
    fireEvent.click(screen.getByRole('button', { name: 'Start update' }))
    expect(screen.getByText('Enter the six-digit code from your authenticator app.')).toHaveAttribute('role', 'alert')
    expect(mutate).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    fireEvent.change(screen.getByLabelText('Recovery code'), { target: { value: 'Ab3_recovery-code' } })
    fireEvent.click(screen.getByRole('button', { name: 'Start update' }))
    await waitFor(() => expect(mutate).toHaveBeenCalledOnce())
    expect(mutate.mock.calls[0][0]).toEqual({
      target_version: '1.3.0', password: 'pw-123456789', totp_code: 'Ab3_recovery-code', idempotency_key: expect.any(String),
    })
  })

  it('drops the error after a change to a recovery code', () => {
    available()
    const reset = vi.fn()
    useApplyUpdate.mockReturnValue({ mutate, isPending: false, isError: true, error: new Error('code is invalid'), reset })
    render(<AdminUpdatePage />)
    fireEvent.click(screen.getByRole('button', { name: 'Update to 1.3.0' }))
    reset.mockClear()
    fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    expect(reset).toHaveBeenCalledOnce()
  })

  it('does not request a TOTP code when two-factor authentication is off', async () => {
    available()
    useMe.mockReturnValue({ data: { user: { totp_enabled: false } } })
    render(<AdminUpdatePage />)

    fireEvent.click(screen.getByRole('button', { name: 'Update to 1.3.0' }))
    fireEvent.change(screen.getByLabelText('Current password'), { target: { value: 'pw-123456789' } })
    expect(screen.queryByLabelText('Authentication code')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Start update' }))

    await waitFor(() => expect(mutate).toHaveBeenCalledOnce())
    expect(mutate.mock.calls[0][0]).not.toHaveProperty('totp_code')
  })

  it('shows active update progress and prevents a second update', () => {
    available({
      job: {
        id: 4, from_version: 'v1.2.0', target_version: 'v1.3.0', deployment_mode: 'binary',
        status: 'backing_up', created_at: '2026-10-14T09:01:00Z', updated_at: '2026-10-14T09:02:00Z',
      },
    })
    render(<AdminUpdatePage />)
    expect(screen.getByRole('status', { name: 'Update progress' })).toHaveTextContent('Backing up the database')
    expect(screen.queryByRole('button', { name: 'Update to 1.3.0' })).not.toBeInTheDocument()
  })

  it('places the update status below the version status', () => {
    available({
      current_version: '1.3.0',
      job: {
        id: 4, from_version: 'v1.2.0', target_version: 'v1.3.0', deployment_mode: 'binary',
        status: 'complete', created_at: '2026-10-14T09:01:00Z', updated_at: '2026-10-14T09:02:00Z', finished_at: '2026-10-14T09:02:00Z',
      },
    })
    render(<AdminUpdatePage />)
    const version = screen.getByText('Version status')
    const complete = within(screen.getByRole('status', { name: 'Update progress' })).getByText('Update complete')
    expect(version.compareDocumentPosition(complete) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it.each([
    ['an older version', 'v1.2.0', true], ['a newer version', '1.4.0', true],
    ['the target', '1.3.0', false], ['a version of unknown order', 'dev', false], ['an unknown version', null, false],
  ])('does not call a finished update complete unless its target is installed: %s', (_, current_version, replaced) => {
    available({ current_version, job: {
      id: 4, from_version: 'v1.2.0', target_version: 'v1.3.0', deployment_mode: 'binary',
      status: 'complete', created_at: '2026-10-14T09:01:00Z', updated_at: '2026-10-14T09:02:00Z', finished_at: '2026-10-14T09:02:00Z',
    } })
    render(<AdminUpdatePage />)
    const status = screen.getByRole('status', { name: 'Update progress' })
    if (replaced) {
      expect(status).toHaveTextContent('Another version is installed now')
      expect(status).toHaveTextContent(`The update to v1.3.0 was completed, but ${current_version} is installed now.`)
      expect(status).not.toHaveTextContent('Update complete')
    } else {
      expect(status).toHaveTextContent('Update complete')
      expect(status).not.toHaveTextContent('Another version')
    }
  })

  it('shows recovery-required instructions prominently', () => {
    available({
      update_available: false,
      job: {
        id: 5, from_version: 'v1.2.0', target_version: 'v1.3.0', deployment_mode: 'docker',
        status: 'recovery_required', created_at: '2026-10-14T09:01:00Z', updated_at: '2026-10-14T09:02:00Z', finished_at: '2026-10-14T09:02:00Z',
      },
    })
    render(<AdminUpdatePage />)
    expect(screen.getByRole('alert')).toHaveTextContent('Manual recovery is required')
    expect(screen.getByRole('alert')).toHaveTextContent('Do not start another update')
  })

  it.each([
    ['1.2.0', true],
    ['1.3.0', false],
    ['v1.10.0', false],
    ['1.3.0-dev', true],
  ])('with %s running, a failed update to 1.3.0 needs a recovery: %s', (current, needed) => {
    available({
      current_version: current, latest_version: '1.11.0',
      job: {
        id: 5, from_version: 'v1.2.0', target_version: 'v1.3.0', deployment_mode: 'docker',
        status: 'recovery_required', created_at: '2026-10-14T09:01:00Z', updated_at: '2026-10-14T09:02:00Z', finished_at: '2026-10-14T09:02:00Z',
      },
    })
    render(<AdminUpdatePage />)
    expect(screen.queryByText('Manual recovery is required') !== null).toBe(needed)
    expect(screen.queryByRole('button', { name: 'Update to 1.11.0' }) === null).toBe(needed)
  })

  it.each([
    ['docker', 'image_not_pinned', true, 'does not name the signed image', true],
    ['docker', 'step_failed', true, 'Previous version still active', true],
    ['docker', 'compose_override', true, 'Another Compose file', true],
    ['docker', 'several_containers', true, 'Keep only the installed one', false],
    ['docker', 'compose_changed', true, 'was changed during the update', false],
    ['docker', 'database_unavailable', true, 'could not read the database', false],
    ['docker', 'interrupted', true, 'You can start it again', false],
    ['binary', 'interrupted_before_activation', true, 'You can start it again', false],
    ['docker', 'image_not_pinned', false, 'does not name the signed image', false],
    ['binary', 'step_failed', true, 'Previous version still active', false],
  ])('says why a %s update failed with %s (newer version: %s)', (mode, code, newer, reason, command) => {
    available({
      update_available: newer,
      job: {
        id: 6, from_version: 'v1.2.0', target_version: 'v1.3.0', deployment_mode: mode, error_code: code,
        status: 'failed', created_at: '2026-10-14T09:01:00Z', updated_at: '2026-10-14T09:02:00Z', finished_at: '2026-10-14T09:02:00Z',
      },
    })
    render(<AdminUpdatePage />)
    expect(screen.getByRole('alert')).toHaveTextContent(reason)
    expect(screen.queryAllByText(/install\.sh \| sudo sh -s -- --mode docker$/)).toHaveLength(command ? 1 : 0)
  })

  it('explains when this deployment cannot be updated from the UI', () => {
    available({ update_supported: false, deployment_mode: undefined })
    render(<AdminUpdatePage />)
    expect(screen.getByText('Updates are not managed here.')).toBeVisible()
    expect(screen.queryByRole('button', { name: 'Update to 1.3.0' })).not.toBeInTheDocument()
  })

  it('explains when a checkout build cannot be compared with a release', () => {
    available({ current_version: 'dev', latest_version: null, checked_at: null, update_available: false, release_url: null })
    render(<AdminUpdatePage />)
    expect(screen.queryByText('Supermetry is up to date.')).not.toBeInTheDocument()
    expect(screen.getByRole('status', { name: 'Version status' })).toHaveTextContent('This build cannot be compared with the latest release.')
  })

  it('shows an up-to-date state without a release link', () => {
    useUpdateStatus.mockReturnValue({
      data: {
        current_version: '1.3.0', latest_version: '1.3.0', update_available: false,
        release_url: null, published_at: null, checked_at: '2026-10-14T09:00:00Z', check_error: null,
        update_supported: true, deployment_mode: 'docker', job: null,
      },
      isPending: false, error: null,
    })
    render(<AdminUpdatePage />)
    expect(screen.getByText('Supermetry is up to date.')).toBeVisible()
    expect(screen.queryByRole('link', { name: 'View release notes' })).not.toBeInTheDocument()
  })

  it('shows release-check and request errors honestly', () => {
    useUpdateStatus.mockReturnValue({
      data: {
        current_version: '1.2.0', latest_version: null, update_available: false,
        release_url: null, published_at: null, checked_at: '2026-10-14T09:00:00Z', check_error: 'GitHub could not be reached.',
        update_supported: true, deployment_mode: 'binary', job: null,
      },
      isPending: false, error: new Error('Status endpoint unavailable.'),
    })
    render(<AdminUpdatePage />)
    const alert = screen.getByRole('alert')
    expect(alert).toHaveTextContent('Status endpoint unavailable.')
    expect(alert).toHaveTextContent('GitHub could not be reached.')
    expect(screen.queryByText('Supermetry is up to date.')).not.toBeInTheDocument()
  })

  it('does not ask an administrator without a password for one', () => {
    available()
    const client = new QueryClient()
    client.setQueryData(['me'], { user: { password_set: false } })
    client.setQueryData(['auth-config'], { signup: 'invite' })
    render(<QueryClientProvider client={client}><AdminUpdatePage /></QueryClientProvider>)
    fireEvent.click(screen.getByRole('button', { name: 'Update to 1.3.0' }))
    expect(screen.getByText(/^Your account has no password/)).toBeVisible()
    expect(document.querySelector('input')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Start update' })).toBeNull()
  })
})
