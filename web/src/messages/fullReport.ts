import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the full report dialog. They live apart from en.ts so the initial bundle does not carry them.
export const fullReport = {
  title: fmt('{name}: full report', (name: string) => ({ name })),
  description: 'Every row in the current range and filters. Search and sort apply to the rows loaded here.',
  descriptionNoSearch: 'Every canonical category in the current range and filters. Free-text search is unavailable in anonymous mode.',
  searchLabel: fmt('Search {dimension}', (dimension: string) => ({ dimension })),
  searchPlaceholder: 'Search rows',
  tableLabel: fmt('{name} full report', (name: string) => ({ name })),
  summary: fmt('{all, select, true {{loaded} rows} other {{shown} of {loaded} rows match}}', (shown: number, loaded: number) => ({ shown, loaded, all: shown === loaded })),
  summaryMore: fmt('{loaded} rows loaded, more available', (loaded: number) => ({ loaded })),
  loadMore: 'Load more rows',
  loadingMore: 'Loading…',
  loading: 'Loading…',
  empty: 'No rows match.',
  sortedAsc: 'sorted ascending',
  sortedDesc: 'sorted descending',
  exportTitle: 'Export',
  columnsLegend: 'Columns to export',
  csv: 'Download CSV',
  json: 'Download JSON',
  exporting: 'Exporting…',
  exported: fmt('Downloaded {file}.', (file: string) => ({ file })),
  exportFailed: 'The export failed. Try again.',
  needOneColumn: 'Choose at least one column to export.',
  noPermission: 'Exporting needs the data export permission. Ask an organization owner or admin for access.',
  exportScope: 'Exports honour the active filters and date range and include the rows not loaded here, up to a limit.',
}

registerCatalogue('fullReport', fullReport)
