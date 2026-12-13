import { registerCatalogue } from '@/lib/i18n'

// Strings of the filter bar and the "Add filter" dialog. Split from shell.ts so pages without filters do not carry them.
// Read them when rendering, never at module scope.
export const shellFilters = {
  bar: {
    segments: 'Segments',
    activeSegment: 'Segments: {name}',
    renameSegment: 'Rename {name}',
    deleteSegment: 'Delete {name}',
    saveAsSegment: 'Save current filters as segment…',
    removeCohortFilter: 'Remove cohort filter {name}',
    cohortFilter: 'Cohort: {name}',
  },
  picker: {
    addFilter: 'Add filter',
    description: 'Choose a dimension, operator, and value.',
    dimension: 'Dimension',
    propertyKey: 'Property key',
    countryCode: 'Country code',
    operator: 'Operator',
    value: 'Value',
    suggestedValues: 'Suggested values',
    suggestionCount: '{value}, {count} events',
    cancel: 'Cancel',
    apply: 'Apply filter',
  },
  dimensions: {
    page: 'Page',
    source: 'Source',
    channel: 'Channel',
    country: 'Country',
    region: 'Region',
    city: 'City',
    browser: 'Browser',
    browser_version: 'Browser version',
    os: 'OS',
    os_version: 'OS version',
    device: 'Device',
    screen_size: 'Screen size',
    language: 'Language',
    hostname: 'Hostname',
    utm_source: 'UTM source',
    utm_medium: 'UTM medium',
    utm_campaign: 'UTM campaign',
    utm_content: 'UTM content',
    utm_term: 'UTM term',
    event: 'Event',
    property: 'Property',
  },
  screenSizes: { mobile: 'Mobile', tablet: 'Tablet', laptop: 'Laptop', desktop: 'Desktop', large: 'Large' },
  operators: { is: 'is', is_not: 'is not', contains: 'contains', starts_with: 'starts with' },
}

registerCatalogue('shellFilters', shellFilters)
