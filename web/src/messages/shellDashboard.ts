import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the dashboard's shared components: main chart, CSV export menu, world map and date picker.
// Split from shell.ts so the initial bundle does not carry them. Read them when rendering, never at module scope.
export const shellDashboard = {
  chart: {
    overTime: '{metric} over time',
    compared: '{value} compared',
    annotations: 'Chart annotations',
    annotationsOn: '{count, plural, one {# annotation} other {# annotations}} on {date}',
    editAnnotation: 'Edit {text}',
    deleteAnnotation: 'Delete {text}',
    notes: 'Chart notes',
    interval: 'Chart interval',
    intervals: { hour: 'Hour', day: 'Day', week: 'Week', month: 'Month' },
    timeColumn: 'time',
  },
  exportMenu: {
    exportCsv: 'Export CSV',
    exporting: 'Exporting…',
    failed: 'CSV export failed.',
    limited: fmt('The file ends at the limit of {rows} rows, so some may be missing. Choose a shorter period or add a filter.', (rows: string) => ({ rows })),
    safeOnly: 'Safe aggregate categories only.',
    verifiedPages: 'Verified pages (partial)',
    options: {
      time: 'Timeseries',
      page: 'Pages',
      entry: 'Entry',
      exit: 'Exit',
      source: 'Sources',
      utm_source: 'UTM',
      country: 'Countries',
      region: 'Regions',
      city: 'Cities',
      browser: 'Browsers',
      os: 'OS',
      device: 'Devices',
      event: 'Events',
    },
  },
  map: {
    label: 'World map',
    tableLabel: 'Country visitors',
    country: 'Country',
    visitors: 'Visitors',
    countryVisitors: '{country}: {value} visitors',
  },
  datePicker: { chooseDay: 'Choose {day}' },
}

registerCatalogue('shellDashboard', shellDashboard)
