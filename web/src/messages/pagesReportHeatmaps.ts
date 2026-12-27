import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the Heatmaps page. Read them when rendering, never at module scope.
export const pagesReportHeatmaps = {
  title: 'Heatmaps',
  description: 'See aggregated clicks and how far visitors scroll, without recording sessions.',
  loading: 'Loading heatmaps',
  loadingReport: 'Loading heatmap report',
  clickOverlay: 'Click density overlay',
  scrollOverlay: 'Scroll reach overlay',
  scrollBand: fmt('{depth}% depth · {reached}% reached', (depth: number, reached: number) => ({ depth, reached })),
  blockedTitle: 'Page preview blocked',
  blockedBody: "The website may block embedding with X-Frame-Options or CSP. Allow Supermetry's host in the website's frame-ancestors directive to show the live page.",
  pageOutline: 'Page outline',
  livePreview: fmt('Live preview of {path}', (path: string) => ({ path })),
  scrollMap: 'Scroll map',
  preview: 'Page preview',
  previewTipLabel: 'About page preview',
  previewTip: 'Choose a popular page and viewport.',
  page: 'Page',
  device: 'Device',
  devices: { mobile: 'Mobile', tablet: 'Tablet', desktop: 'Desktop' },
  totals: fmt('{clicks} clicks · {pageviews} pageviews sampled', (clicks: number, pageviews: number) => ({ clicks, pageviews })),
  busiestOnly: 'Only the most clicked spots are shown. The total includes clicks in quieter spots too.',
  clicksFrom: fmt('Clicks are available from {date}. Earlier clicks in this range are not shown; scroll depth covers the whole range.', (date: string) => ({ date })),
  emptyTitle: 'No heatmap data for this selection',
  emptyDescription: 'Try another page, device, or date range.',
}

registerCatalogue('pagesReportHeatmaps', pagesReportHeatmaps)
