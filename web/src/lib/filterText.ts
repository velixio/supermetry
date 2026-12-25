import { countryName } from '@/lib/country'
import { interpolate } from '@/lib/i18n'
import type { Filter } from '@/lib/search'
import { shellFilters } from '@/messages/shellFilters'

function words(record: Record<string, string>, key: string): string {
  return record[key] ?? key
}

function valueText({ dimension, values }: Filter): string {
  if (dimension === 'country') return values.map(countryName).join(', ')
  if (dimension === 'device' || dimension === 'screen_size') return values.map((value) => words(shellFilters.screenSizes, value)).join(', ')
  // A region or city comes with the code of its country.
  if ((dimension === 'region' || dimension === 'city') && values.length === 2) return `${values[0]}, ${countryName(values[1])}`
  return values.join(', ')
}

/** A filter in the words of the "Add filter" dialog, for example "Country is Germany". */
export function filterText(filter: Filter): string {
  const dimension = filter.dimension.startsWith('prop:') ? filter.dimension.slice(5) : words(shellFilters.dimensions, filter.dimension)
  return interpolate(shellFilters.bar.chip, { dimension, operator: words(shellFilters.operators, filter.operator), value: valueText(filter) })
}

/** The spoken label of the button that removes the filter. */
export function removeFilterText(filter: Filter): string {
  return interpolate(shellFilters.bar.removeFilter, { filter: filterText(filter) })
}
