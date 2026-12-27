import { renderAuthorized as render } from '@/test/authorization'
import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { useDeleteProfile, useProfile, useProfileErasure, useRetryProfileErasure } = vi.hoisted(() => ({
  useDeleteProfile: vi.fn(),
  useProfile: vi.fn(),
  useProfileErasure: vi.fn(),
  useRetryProfileErasure: vi.fn(),
}))
vi.mock('./api', () => ({ useDeleteProfile, useProfile, useProfileErasure, useRetryProfileErasure }))

import { ProfileDetailPage } from './ProfileDetailPage'

afterEach(cleanup)

beforeEach(() => {
  useProfileErasure.mockReturnValue({ data: undefined })
  useRetryProfileErasure.mockReturnValue({ mutate: vi.fn(), isPending: false })
})

function profileFixture() {
  return {
    data: { id: 12, site_id: 7, external_id: 'ada-42', traits: {}, first_seen_at: '', last_seen_at: '', timeline: [], next_cursor: null },
    isPending: false,
    isError: false,
    isFetching: false,
  }
}

function renderPage(role: 'owner' | 'admin' | 'editor' | 'viewer' = 'owner', app = false) {
  return render(page(role, app))
}

function page(role: 'owner' | 'admin' | 'editor' | 'viewer' = 'owner', app = false) {
  return (
    <QueryClientProvider client={new QueryClient()}>
      <ProfileDetailPage timeZone="UTC"
        onDeleted={() => undefined}
        onFirst={() => undefined}
        onNext={() => undefined}
        onPrevious={() => undefined}
        orgId={1}
        page={1}
        profileId={12}
        siteId={7}
        app={app}
        role={role}
      />
    </QueryClientProvider>
  )
}

describe('ProfileDetailPage', () => {
  it('says from which day on all events are there', () => {
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false })
    const fixture = profileFixture()
    useProfile.mockReturnValue({ ...fixture, data: { ...fixture.data, data_available_from: '2026-10-03' } })
    renderPage()
    expect(screen.getByText('Details for this view are available from Oct 3, 2026. Older details are no longer kept.')).toBeVisible()
  })

  it('names events without a name in the chosen language', () => {
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false })
    const fixture = profileFixture()
    const event = { ts: '2026-10-08T10:00:00Z', name: '', path: '/', session_id: 'a', has_replay: false }
    useProfile.mockReturnValue({ ...fixture, data: { ...fixture.data, timeline: [{ ...event, kind: 0 }, { ...event, kind: 1 }] } })
    renderPage()
    expect(screen.getByRole('cell', { name: 'Pageview' })).toBeVisible()
    expect(screen.getByRole('cell', { name: 'Time on page' })).toBeVisible()
  })

  it('does not render a cached profile from a different site', () => {
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useProfile.mockReturnValue({ data: { id: 12, site_id: 99, external_id: 'FOREIGN_PROFILE', traits: { email: 'private@example.test' }, timeline: [] }, isPending: false, isError: false })
    renderPage()
    expect(screen.getByRole('alert')).toHaveTextContent('selected project')
    expect(screen.queryByText('FOREIGN_PROFILE')).not.toBeInTheDocument()
    expect(screen.queryByText('private@example.test')).not.toBeInTheDocument()
  })

  it('shows traits and pages through the hot-tier event timeline', () => {
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useProfile.mockImplementation((_id: number, _orgId: number, _siteId: number, cursor?: string) => ({
      data: {
        id: 12,
        site_id: 7,
        external_id: 'ada-42',
        traits: { plan: 'pro', region: 'eu' },
        first_seen_at: '2026-10-01T10:00:00Z',
        last_seen_at: '2026-10-08T10:00:00Z',
        timeline: [{ ts: '2026-10-08T10:00:00Z', kind: 'event', name: 'Signup', path: '/pricing', props: { source: 'nav' } }],
        next_cursor: cursor ? null : 'events-2',
      },
      isPending: false,
      isError: false,
      isFetching: false,
    }))

    renderPage()

    expect(screen.queryByRole('main')).not.toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'ada-42' })).toBeVisible()
    expect(screen.getByText('plan')).toBeVisible()
    expect(screen.getByText('pro')).toBeVisible()
    expect(screen.getByText('Signup')).toBeVisible()
    expect(screen.getByText('/pricing')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Next' })).toBeEnabled()
  })

  it('names the content of error events before an install of an app project is deleted', async () => {
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false, error: null })
    useProfile.mockReturnValue({
      data: { id: 12, site_id: 7, external_id: 'i:ab', traits: {}, first_seen_at: '', last_seen_at: '', timeline: [], next_cursor: null },
      isPending: false,
      isError: false,
      isFetching: false,
    })
    renderPage('owner', true)
    fireEvent.click(screen.getByRole('button', { name: 'Delete profile' }))
    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveTextContent("This deletes the event bodies, attachments and feedback of this install's error events, whoever used it, and removes the install's ID from error events and sessions. This permanently erases this profile")
    expect(dialog).toHaveTextContent('This action cannot be undone.')
  })

  it('requires an accessible confirmation before an owner deletes a profile', async () => {
    const mutate = vi.fn()
    useDeleteProfile.mockReturnValue({ mutate, isPending: false, error: null })
    useProfile.mockReturnValue({
      data: { id: 12, site_id: 7, external_id: 'ada-42', traits: {}, first_seen_at: '', last_seen_at: '', timeline: [], next_cursor: null },
      isPending: false,
      isError: false,
      isFetching: false,
    })

    renderPage('owner')
    fireEvent.click(screen.getByRole('button', { name: 'Delete profile' }))

    expect(await screen.findByRole('alertdialog')).toHaveAccessibleName('Delete ada-42?')
    expect(screen.getByText(/permanently erases this profile and its events/i)).toBeVisible()
    expect(screen.getByText(/historical aggregate rollups cannot be un-counted/i)).toBeVisible()
    expect(screen.getByRole('alertdialog')).not.toHaveTextContent('error events')
    fireEvent.click(screen.getByRole('button', { name: 'Delete profile permanently' }))
    expect(mutate).toHaveBeenCalledWith(12)
  })

  it('does not offer profile deletion to editors', () => {
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useProfile.mockReturnValue({
      data: { id: 12, site_id: 7, external_id: 'ada-42', traits: {}, first_seen_at: '', last_seen_at: '', timeline: [], next_cursor: null },
      isPending: false,
      isError: false,
      isFetching: false,
    })

    renderPage('editor')
    expect(screen.queryByRole('button', { name: 'Delete profile' })).not.toBeInTheDocument()
  })

  it('shows deletion in progress while an accepted erasure is running', () => {
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false, data: { erasure_id: 91, status: 'pending' } })
    useProfileErasure.mockReturnValue({ data: { id: 91, status: 'running' } })
    useProfile.mockReturnValue(profileFixture())

    renderPage()

    expect(screen.getByText('Deletion in progress')).toBeVisible()
    expect(screen.queryByRole('button', { name: 'Delete profile' })).not.toBeInTheDocument()
  })

  it('shows deleted after the erasure completes', () => {
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false, data: { erasure_id: 91, status: 'pending' } })
    useProfileErasure.mockReturnValue({ data: { id: 91, status: 'done' } })
    useProfile.mockReturnValue(profileFixture())

    renderPage()

    expect(screen.getByText('Deleted')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Back to profiles' })).toBeVisible()
  })

  it('says what a finished erasure left', () => {
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false, data: { erasure_id: 91, status: 'pending' } })
    useProfileErasure.mockReturnValue({ data: { id: 91, status: 'done', custom_events_kept: 12, shared_sessions_kept: 3, linked_app_events_anonymized: 5, linked_app_records_kept: 7 } })
    useProfile.mockReturnValue(profileFixture())

    const { unmount } = renderPage()
    expect(screen.getByText('Older custom events kept because they may belong to someone else: 12')).toBeVisible()
    expect(screen.getByText('Visits kept because someone else was identified in them first: at least 3')).toBeVisible()
    expect(screen.getByText("Error reports in the linked app project that no longer carry this person's ID: 5")).toBeVisible()
    expect(screen.getByText(/^Records with the same user ID in the linked app project, kept because they may belong to someone else: 7\./)).toBeVisible()
    expect(screen.getByText(/^Not included: other app projects, exports and backups/)).toBeVisible()
    unmount()

    // Nothing to report, or a request from before the counts existed.
    useProfileErasure.mockReturnValue({ data: { id: 91, status: 'done', custom_events_kept: 0, shared_sessions_kept: null, linked_app_events_anonymized: 0, linked_app_records_kept: null } })
    renderPage()
    expect(screen.queryByText(/kept because|linked app project that/)).not.toBeInTheDocument()
    expect(screen.getByText(/^Not included: other app projects, exports and backups/)).toBeVisible()
  })

  it('still shows the erasure when the profile is gone after a reload of the data', () => {
    const retry = vi.fn()
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false, data: { erasure_id: 91, status: 'pending' } })
    useProfileErasure.mockReturnValue({ data: { id: 91, status: 'pending', last_error: 'the old storage was not cleaned' } })
    useProfile.mockReturnValue(profileFixture())
    const { rerender } = renderPage()
    expect(screen.getByText('the old storage was not cleaned')).toBeVisible()

    useProfile.mockReturnValue({ data: undefined, isPending: false, isError: true, error: new Error('profile not found') })
    useProfileErasure.mockReturnValue({ data: { id: 91, status: 'failed', last_error: 'blob storage unavailable' } })
    useRetryProfileErasure.mockReturnValue({ mutate: retry, isPending: false })
    rerender(page())
    expect(screen.queryByText('profile not found')).not.toBeInTheDocument()
    expect(screen.getByText('blob storage unavailable')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalledWith(91)
  })

  it('says why an erasure waits', () => {
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false, data: { erasure_id: 91, status: 'pending' } })
    useProfileErasure.mockReturnValue({ data: { id: 91, status: 'pending', last_error: 'the old storage was not cleaned' } })
    useProfile.mockReturnValue(profileFixture())

    renderPage()
    expect(screen.getByText('the old storage was not cleaned')).toBeVisible()
    expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument()
  })

  it('shows a failed erasure and lets an owner retry it', () => {
    const retry = vi.fn()
    useDeleteProfile.mockReturnValue({ mutate: vi.fn(), isPending: false, data: { erasure_id: 91, status: 'pending' } })
    useProfileErasure.mockReturnValue({ data: { id: 91, status: 'failed', last_error: 'blob storage unavailable' } })
    useRetryProfileErasure.mockReturnValue({ mutate: retry, isPending: false })
    useProfile.mockReturnValue(profileFixture())

    renderPage()
    expect(screen.getByText('Failed')).toBeVisible()
    expect(screen.getByText('blob storage unavailable')).toBeVisible()

    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalledWith(91)
  })
})
