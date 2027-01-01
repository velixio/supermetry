import { renderAuthorized as render } from '@/test/authorization'
import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

const { useProfiles } = vi.hoisted(() => ({ useProfiles: vi.fn() }))
vi.mock('./api', () => ({ useProfiles }))

import { ProfilesPage } from './ProfilesPage'
import { renderAuthorizedWithRouter as renderWithRouter } from '@/test/authorization'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

describe('ProfilesPage', () => {
  it('explains opt-in identity and page-load identification when profiles are disabled', () => {
    useProfiles.mockReturnValue({
      data: { profiles_enabled: false, data: [], next_cursor: null },
      isPending: false,
      isError: false,
    })

    render(<ProfilesPage timeZone="UTC" orgId={1} orgSlug="acme" page={1} search="" siteId={7} siteSlug="docs" onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSearchChange={() => undefined} />)

    expect(screen.queryByRole('main')).not.toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Profiles are disabled' })).toBeVisible()
    expect(screen.getByText(/enable profiles in project settings/i)).toBeVisible()
    expect(screen.getByText(/supermetry\.identify\("user-123"/)).toBeVisible()
    expect(screen.getByText(/call on every page load/i)).toBeVisible()
  })

  it('keeps cards visible at 700px with a 20px default font', async () => {
    vi.stubGlobal('innerWidth', 700)
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query !== '(min-width: 40rem)',
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    useProfiles.mockReturnValue({
      data: { profiles_enabled: true, data: [{ id: 12, external_id: 'ada-42', last_seen_at: '2026-10-08T10:00:00Z', sessions: 4, events: 19 }] },
      isPending: false, isError: false,
    })
    renderWithRouter(<ProfilesPage timeZone="UTC" orgId={1} orgSlug="acme" page={1} search="" siteId={7} siteSlug="docs" onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSearchChange={() => undefined} />)

    expect(await screen.findByRole('list', { name: 'Profiles' })).toBeVisible()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })

  it('searches profiles and renders cursor pagination', async () => {
    vi.stubGlobal('innerWidth', 640)
    const onNext = vi.fn()
    const onSearchChange = vi.fn()
    useProfiles.mockImplementation((_siteId: number, _orgId: number, search: string, cursor?: string) => ({
      data: {
        profiles_enabled: true,
        data: search === 'ada' ? [{
          id: 12,
          site_id: 7,
          external_id: 'ada-42',
          traits: { plan: 'pro' },
          first_seen_at: '2026-10-01T10:00:00Z',
          last_seen_at: '2026-10-08T10:00:00Z',
          sessions: 4,
          events: 19,
        }] : [],
        next_cursor: cursor ? null : 'next-1',
        total: 26,
        total_capped: false,
        data_available_from: '2026-10-03',
      },
      isPending: false,
      isError: false,
      isFetching: false,
    }))

    const page = <ProfilesPage timeZone="UTC" orgId={1} orgSlug="acme" page={1} search="ada" siteId={7} siteSlug="docs" onFirst={() => undefined} onNext={onNext} onPrevious={() => undefined} onSearchChange={onSearchChange} />
    const { unmount } = renderWithRouter(page)
    fireEvent.change(await screen.findByRole('searchbox', { name: 'Search profiles' }), { target: { value: 'grace' } })
    expect(onSearchChange).toHaveBeenCalledWith('grace')

    const table = screen.getByRole('table', { name: 'Profiles' })
    expect(within(table).getByRole('link', { name: 'ada-42' })).toHaveAttribute('href', '/app/acme/docs/profiles/12')
    expect(screen.getByRole('cell', { name: '19' })).toBeVisible()
    expect(screen.getByText('ada-42')).toBeVisible()
    expect(screen.queryByRole('list', { name: 'Profiles' })).not.toBeInTheDocument()
    unmount()

    vi.stubGlobal('innerWidth', 639)
    renderWithRouter(page)
    const cards = await screen.findByRole('list', { name: 'Profiles' })
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    expect(screen.getByText('ada-42')).toBeVisible()
    expect(cards).toHaveClass('sm:hidden')
    const card = within(within(cards).getByRole('listitem'))
    expect(card.getByRole('link', { name: 'ada-42' })).toHaveAttribute('href', '/app/acme/docs/profiles/12')
    expect(card.getByText('Last seen').nextElementSibling).toHaveTextContent('Oct 8, 2026')
    expect(card.getByText('Sessions').nextElementSibling).toHaveTextContent('4')
    expect(card.getByText('Events').nextElementSibling).toHaveTextContent('19')
    expect(screen.getByText('Times in UTC')).toBeVisible()
    expect(screen.getByText('Details for this view are available from Oct 3, 2026. Older details are no longer kept.')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Next' }))
    expect(onNext).toHaveBeenCalledWith('next-1')
  })
})
