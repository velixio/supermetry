import '@testing-library/jest-dom/vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { useHeatmapReport, useHeatmapSite, useStats } = vi.hoisted(() => ({
  useHeatmapReport: vi.fn(),
  useHeatmapSite: vi.fn(),
  useStats: vi.fn(),
}))

vi.mock('./api', () => ({ useHeatmapReport, useHeatmapSite }))
vi.mock('@/lib/stats', () => ({ useStats }))

import { tabsWithoutTheirPanel } from '@/components/ui/tabsTestUtils'

import { HeatmapsPage } from './HeatmapsPage'

const report = {
  cells: [
    { gx: 25, gy: 10, clicks: 3 },
    { gx: 75, gy: 40, clicks: 9 },
  ],
  scroll_bands: [
    { band: 10, share: 1 },
    { band: 50, share: 0.64 },
    { band: 90, share: 0.18 },
  ],
  totals: { pageviews_sampled: 42, clicks: 12 },
}

function renderPage(overrides: Partial<React.ComponentProps<typeof HeatmapsPage>> = {}) {
  const props: React.ComponentProps<typeof HeatmapsPage> = {
    siteId: 7,
    orgId: 3,
    dateRange: { from: '2026-10-01', to: '2026-10-08' },
    device: 'mobile',
    path: '/pricing',
    onChange: vi.fn(),
    ...overrides,
  }
  return { ...render(<HeatmapsPage {...props} />), props }
}

describe('HeatmapsPage', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    useHeatmapSite.mockReturnValue({
      data: { allowed_hosts: ['shop.supermetry.com'], heatmaps_enabled: true },
      isPending: false,
      isError: false,
    })
    useStats.mockReturnValue({
      data: { rows: [{ page: '/pricing' }, { page: '/docs' }] },
      isPending: false,
      isError: false,
    })
    useHeatmapReport.mockReturnValue({
      data: report,
      isPending: false,
      isLoading: false,
      isError: false,
    })
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({
      clearRect: vi.fn(),
      setTransform: vi.fn(),
      createRadialGradient: vi.fn(() => ({ addColorStop: vi.fn() })),
      beginPath: vi.fn(),
      arc: vi.fn(),
      fill: vi.fn(),
      set fillStyle(_value: string | CanvasGradient | CanvasPattern) {},
      set globalAlpha(_value: number) {},
    } as unknown as CanvasRenderingContext2D)
  })

  afterEach(() => {
    cleanup()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('announces omitted spots only when the displayed clicks fall short of the total', () => {
    useHeatmapReport.mockReturnValueOnce({ data: { ...report, totals: { ...report.totals, clicks: 13 } } })
    const { rerender, props } = renderPage()
    expect(screen.getByText(/Only the most clicked spots/)).toHaveAttribute('role', 'status')
    rerender(<HeatmapsPage {...props} />)
    expect(screen.queryByText(/Only the most clicked spots/)).not.toBeInTheDocument()
  })

  it('has no tab that names a panel which does not exist', () => {
    renderPage()
    expect(screen.getAllByRole('tab')).toHaveLength(3)
    expect(tabsWithoutTheirPanel()).toEqual([])
  })

  it('waits for demo generation before caching a report even if the popular pages list is empty', () => {
    const site = { is_demo: true, heatmaps_enabled: true, allowed_hosts: ['www.demo.example'] }
    useHeatmapSite.mockReturnValueOnce({ data: { ...site, demo_ready: false } })
    useStats.mockReturnValue({ data: { rows: [] } })
    const { props, rerender } = renderPage({ path: '' })
    expect(useHeatmapReport).toHaveBeenLastCalledWith(7, props.dateRange, '/', 'mobile', false)
    expect(screen.getByLabelText('Loading heatmaps')).toBeVisible()
    useHeatmapSite.mockReturnValue({ data: { ...site, demo_ready: true } })
    rerender(<HeatmapsPage {...props} />)
    expect(useHeatmapReport).toHaveBeenLastCalledWith(7, props.dateRange, '/', 'mobile', true)
  })

  it('opens a populated demo page with both overlays and never frames the host', () => {
    useHeatmapSite.mockReturnValue({ data: { is_demo: true, heatmaps_enabled: true, allowed_hosts: ['www.demo.example'] } })
    useStats.mockReturnValue({ data: { rows: [{ page: '/docs' }, { page: '/' }] } })
    const { container } = renderPage({ path: '' })
    expect(screen.getByLabelText('Page')).toHaveValue('/')
    expect(screen.getByLabelText('Click density overlay')).toBeVisible()
    expect(screen.getByText('50% depth · 64% reached')).toBeVisible()
    expect(screen.getByText('Create account')).toBeVisible()
    expect(screen.getByText('Clicks 3')).toBeVisible()
    expect(container.querySelector('iframe')).toBeNull()
    act(() => vi.advanceTimersByTime(4_000))
    expect(screen.queryByText('Page preview blocked')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Scroll map', pressed: true }))
    expect(screen.queryByLabelText('Scroll reach overlay')).not.toBeInTheDocument()
  })

  it('renders the selected live page in a sandboxed device preview', () => {
    const { props } = renderPage()

    expect(screen.queryByRole('main')).not.toBeInTheDocument()
    const frame = screen.getByTitle('Live preview of /pricing')
    expect(frame).toHaveAttribute('sandbox', 'allow-same-origin allow-scripts')
    expect(frame).toHaveAttribute('src', 'https://shop.supermetry.com/pricing')
    expect(frame).toHaveStyle({ width: '390px' })

    fireEvent.change(screen.getByLabelText('Page'), { target: { value: '/docs' } })
    expect(props.onChange).toHaveBeenCalledWith({ device: 'mobile', path: '/docs' })
  })

  it('waits for popular pages only when the URL has no path', () => {
    useStats.mockReturnValue({ isPending: true })
    useHeatmapReport.mockReturnValueOnce({ isPending: true, isLoading: false })

    const { rerender, props } = renderPage({ path: '' })
    expect(screen.getByLabelText('Loading heatmap report')).toBeVisible()

    rerender(<HeatmapsPage {...props} path="/pricing" />)
    expect(screen.getByTitle('Live preview of /pricing')).toBeVisible()
  })

  it('stops loading when there are no popular pages to select', () => {
    useStats.mockReturnValue({ data: { rows: [] }, isPending: false, isError: false })
    useHeatmapReport.mockReturnValue({ isPending: true, isLoading: false })

    renderPage({ path: '' })

    expect(screen.getByText('No heatmap data for this selection')).toBeVisible()
    expect(screen.queryByLabelText('Loading heatmap report')).not.toBeInTheDocument()
  })

  it('retries the popular pages request when no path is selected', () => {
    const refetch = vi.fn()
    useStats.mockReturnValue({ isError: true, error: { detail: 'Pages unavailable' }, refetch })
    useHeatmapReport.mockReturnValue({ isPending: true, isLoading: false })

    renderPage({ path: '' })

    expect(screen.getByRole('alert')).toHaveTextContent('Pages unavailable')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(refetch).toHaveBeenCalledOnce()
  })

  it('keeps the desktop frame and overlay at the same scrolling width', () => {
    renderPage({ device: 'desktop' })

    const frame = screen.getByTitle('Live preview of /pricing')
    const canvas = screen.getByLabelText('Click density overlay')
    expect(canvas.parentElement).toBe(frame.parentElement)
    expect(canvas).toHaveClass('w-full')
    const preview = frame.parentElement!
    expect(preview).toHaveStyle({ width: frame.style.width })
    expect(preview.style.maxWidth).not.toBe('100%')
    expect(preview.closest('[role="region"]')).toHaveClass('overflow-x-auto')
    expect(preview.closest('[role="region"]')).toHaveAttribute('tabindex', '0')
  })

  it('preserves a URL-selected page that is outside the current top pages', () => {
    renderPage({ path: '/campaign' })

    expect(screen.getByLabelText('Page')).toHaveValue('/campaign')
    expect(screen.getByTitle('Live preview of /campaign')).toHaveAttribute(
      'src',
      'https://shop.supermetry.com/campaign',
    )
  })

  it('says from when clicks are available if the range starts earlier', () => {
    renderPage()
    expect(screen.queryByText(/^Clicks are available from/)).not.toBeInTheDocument()
    cleanup()
    useHeatmapReport.mockReturnValue({ data: { ...report, clicks_available_from: '2026-09-23' }, isPending: false, isLoading: false, isError: false })
    renderPage()
    expect(screen.getByText(/^Clicks are available from Sep 23, 2026\./)).toBeVisible()
  })

  it('says from when it has everything if the scroll depth is missing, and shows none', () => {
    useHeatmapReport.mockReturnValue({ data: { ...report, clicks_available_from: '2026-09-01', scroll_available_from: '2026-09-23' }, isPending: false, isLoading: false, isError: false })
    renderPage()
    expect(screen.getByRole('status')).toHaveTextContent('Details for this view are available from Sep 23, 2026. Older details are no longer kept.')
    expect(screen.queryByText(/scroll depth covers the whole range/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Scroll map' }))
    expect(screen.queryByText(/reached/i)).not.toBeInTheDocument()
  })

  it('switches device widths and draws click cells on a canvas', () => {
    const { props } = renderPage({ device: 'desktop' })

    expect(screen.getByTitle('Live preview of /pricing')).toHaveStyle({ width: '1280px' })
    const tablet = screen.getByRole('tab', { name: 'Tablet' })
    fireEvent.pointerDown(tablet, { button: 0, ctrlKey: false })
    fireEvent.click(tablet)
    expect(props.onChange).toHaveBeenCalledWith({ device: 'tablet', path: '/pricing' })
    expect(screen.getByLabelText('Click density overlay')).toBeVisible()
    expect(screen.getByText(/pageviews sampled/)).toHaveTextContent('12 clicks · 42 pageviews sampled')
  })

  it('caps the canvas bitmap while preserving a tall page overlay', () => {
    useHeatmapReport.mockReturnValue({
      data: {
        ...report,
        cells: [{ gx: 50, gy: 4999, clicks: 1 }],
      },
      isPending: false,
      isLoading: false,
      isError: false,
    })

    renderPage({ device: 'desktop' })

    const canvas = screen.getByLabelText('Click density overlay')
    expect(canvas).toHaveAttribute('width', '640')
    expect(canvas).toHaveAttribute('height', '8192')
    expect(canvas.parentElement).toHaveStyle({ height: '100000px' })
  })

  it('shows scroll reach bands and allows hiding them', () => {
    renderPage()

    fireEvent.click(screen.getByRole('button', { name: 'Scroll map' }))
    expect(screen.getByText('50% depth · 64% reached')).toBeVisible()
    expect(screen.getByText('90% depth · 18% reached')).toBeVisible()

    fireEvent.click(screen.getByRole('button', { name: 'Scroll map' }))
    expect(screen.queryByText('50% depth · 64% reached')).not.toBeInTheDocument()
  })

  it('falls back to a page-height grid when the iframe does not load', () => {
    renderPage()

    act(() => vi.advanceTimersByTime(4_000))

    expect(screen.getByText('Page preview blocked')).toBeVisible()
    expect(screen.getByText(/frame-ancestors/i)).toBeVisible()
    expect(screen.getByLabelText('Page outline')).toHaveStyle({ height: '820px' })
  })

  it('keeps a successfully loaded iframe after the fallback deadline', () => {
    renderPage()
    const frame = screen.getByTitle('Live preview of /pricing')

    fireEvent.load(frame)
    act(() => vi.advanceTimersByTime(4_000))

    expect(screen.getByTitle('Live preview of /pricing')).toBeVisible()
    expect(screen.queryByText('Page preview blocked')).not.toBeInTheDocument()
  })

  it('explains the required setup when heatmaps are disabled', () => {
    useHeatmapSite.mockReturnValue({
      data: { allowed_hosts: ['shop.supermetry.com'], heatmaps_enabled: false },
      isPending: false,
      isError: false,
    })

    renderPage()

    expect(screen.getByRole('heading', { level: 1, name: 'Heatmaps' })).toBeVisible()
    expect(screen.getByText('No heatmaps yet')).toBeVisible()
    expect(screen.getByText('See where visitors click and how far they scroll.')).toBeVisible()
    expect(screen.queryByTitle('Live preview of /pricing')).not.toBeInTheDocument()
  })

  it('does not mistake a failed site settings request for a disabled heatmap', () => {
    const refetch = vi.fn()
    useHeatmapSite.mockReturnValue({
      error: { detail: 'Project settings could not be loaded.' },
      isPending: false,
      isError: true,
      refetch,
    })

    renderPage()

    expect(screen.getByRole('alert')).toHaveTextContent('Project settings could not be loaded.')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(refetch).toHaveBeenCalledOnce()
    expect(screen.queryByText('No heatmaps yet')).not.toBeInTheDocument()
  })

  it('shows a retryable error when the heatmap query fails', () => {
    const refetch = vi.fn()
    useHeatmapReport.mockReturnValue({
      error: { detail: 'The heatmap query timed out.' },
      isPending: false,
      isLoading: false,
      isError: true,
      refetch,
    })

    renderPage()

    expect(screen.getByRole('alert')).toHaveTextContent('The heatmap query timed out.')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(refetch).toHaveBeenCalledOnce()
  })

  it('shows an empty state when zero-value scroll bands contain no samples', () => {
    useHeatmapReport.mockReturnValue({
      data: {
        cells: [],
        scroll_bands: Array.from({ length: 10 }, (_, index) => ({ band: (index + 1) * 10, share: 0 })),
        totals: { pageviews_sampled: 0, clicks: 0 },
      },
      isPending: false,
      isLoading: false,
      isError: false,
    })

    renderPage()

    expect(screen.getByText('No heatmap data for this selection')).toBeVisible()
    expect(screen.queryByTitle('Live preview of /pricing')).not.toBeInTheDocument()
  })
})
